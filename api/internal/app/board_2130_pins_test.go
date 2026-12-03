// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package app

// board_2130_pins_test.go — issue #2130's born-red pins (owner ruling
// 2026-12-03): a delivered nudge AUTO-STARTS the claimant's turn, and
// that turn's own events (turn-start message shells, the model's
// reasoning/text streaming, the delivered message's message_count bump)
// read as post-sentinel REACTION → ladderRenew (+45m) — so a totally
// silent worker never wedges on the first sentinel (probe B on the
// deployed v0.44.20: park→wedge 1h50m20s, bounded only by the 90m #2043
// lapse arm).
//
// The tightening: the reaction predicate requires evidence beyond
// turn-start — a real TOOL call. Message-only non-response (shells +
// reasoning/text parts + count deltas) reaches the quiet arms on the
// FIRST sentinel; a genuinely reacting worker (real tool call —
// board_heartbeat, board writes, any MCP tool) still renews.
//
//	2130-A   the reaction predicate: post-sentinel turn-start/parts
//	         frames and the DB count leg do not answer the ordinal
//	         question; a TOOL part does.
//	2130-B   the movement scoping: while the ordinal question is live
//	         (the row carries a nudge), message-only movement does not
//	         renew either — the ladder's renewal case is fed the
//	         reaction class only, so the auto-started turn cannot renew
//	         through the movement arm it poisoned first.
//	2130     the incident, end to end through the PRODUCTION wiring
//	         (real engine + production hub + production nudger): the
//	         probe-B silent worker wedges within ONE measure window of
//	         its FIRST nudge; the tool-calling worker renews (no
//	         regression).

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	abiv1 "github.com/lenaxia/llmsafespaces/pkg/abi/v1"
	"github.com/lenaxia/llmsafespaces/pkg/board"
)

// silentTurnFrames emits the probe-B silent turn's full frame shape
// after a sentinel: the harness admits the delivered message (a
// MESSAGE_START for the user prompt), opens the assistant shell
// (another MESSAGE_START), the model streams its internal reasoning and
// one closing text part, and the message completes — ZERO tool calls,
// zero heartbeats (transcript-verified in the probe evidence). Every
// frame is WORKER-class under the #2040 movement allowlist; none is a
// tool call.
func silentTurnFrames(hub *boardLivenessHub, ws, ref string) {
	hub.ObserveFrame(ws, &abiv1.Event{
		Type: abiv1.EventType_EVENT_TYPE_MESSAGE_START, InternalSessionId: ref,
		Message: &abiv1.Message{Type: abiv1.MessageType_MESSAGE_TYPE_USER, Text: "BOARD LEASE NUDGE: ..."},
	})
	hub.ObserveFrame(ws, &abiv1.Event{
		Type: abiv1.EventType_EVENT_TYPE_MESSAGE_START, InternalSessionId: ref,
		Message: &abiv1.Message{Type: abiv1.MessageType_MESSAGE_TYPE_ASSISTANT},
	})
	hub.ObserveFrame(ws, &abiv1.Event{
		Type: abiv1.EventType_EVENT_TYPE_PART_START, InternalSessionId: ref,
		Part: &abiv1.Part{Type: abiv1.PartType_PART_TYPE_REASONING, Payload: &abiv1.Part_Reasoning{Reasoning: "internal reasoning about the nudge"}},
	})
	hub.ObserveFrame(ws, &abiv1.Event{
		Type: abiv1.EventType_EVENT_TYPE_PART_END, InternalSessionId: ref,
		Part: &abiv1.Part{Type: abiv1.PartType_PART_TYPE_REASONING, Payload: &abiv1.Part_Reasoning{Reasoning: "internal reasoning about the nudge"}},
	})
	hub.ObserveFrame(ws, &abiv1.Event{
		Type: abiv1.EventType_EVENT_TYPE_PART_START, InternalSessionId: ref,
		Part: &abiv1.Part{Type: abiv1.PartType_PART_TYPE_TEXT, Payload: &abiv1.Part_Text{Text: "staying silent per the probe charter"}},
	})
	hub.ObserveFrame(ws, &abiv1.Event{
		Type: abiv1.EventType_EVENT_TYPE_PART_END, InternalSessionId: ref,
		Part: &abiv1.Part{Type: abiv1.PartType_PART_TYPE_TEXT, Payload: &abiv1.Part_Text{Text: "staying silent per the probe charter"}},
	})
	hub.ObserveFrame(ws, &abiv1.Event{
		Type: abiv1.EventType_EVENT_TYPE_MESSAGE_END, InternalSessionId: ref,
		Message: &abiv1.Message{Type: abiv1.MessageType_MESSAGE_TYPE_ASSISTANT},
	})
}

// toolCallFrames emits the genuinely-reacting worker's shape: a real
// tool call (PART_START/END carrying a TOOL part — board_heartbeat, a
// board write, any MCP tool) after the sentinel.
func toolCallFrames(hub *boardLivenessHub, ws, ref string) {
	hub.ObserveFrame(ws, &abiv1.Event{
		Type: abiv1.EventType_EVENT_TYPE_PART_START, InternalSessionId: ref,
		Part: &abiv1.Part{Type: abiv1.PartType_PART_TYPE_TOOL,
			Payload: &abiv1.Part_Tool{Tool: &abiv1.ToolPart{CallId: "call-1", Name: "board_heartbeat"}}},
	})
	hub.ObserveFrame(ws, &abiv1.Event{
		Type: abiv1.EventType_EVENT_TYPE_PART_END, InternalSessionId: ref,
		Part: &abiv1.Part{Type: abiv1.PartType_PART_TYPE_TOOL,
			Payload: &abiv1.Part_Tool{Tool: &abiv1.ToolPart{CallId: "call-1", Name: "board_heartbeat"}}},
	})
}

// TestPin_2130A_TurnStartAloneIsNotReaction — the reaction predicate:
// turn-start/parts events after the sentinel — the exact frames a
// delivered nudge's auto-started turn emits — are NOT an answer; the DB
// message_count leg (bumped by the delivered message and the silent
// turn's own assistant message) is message-only evidence and answers
// nothing either. A real TOOL call after the sentinel is the reaction.
func TestPin_2130A_TurnStartAloneIsNotReaction(t *testing.T) {
	pool := livenessPool(t)
	ctx := context.Background()
	ws := "ws-2130a-" + uuid.New().String()[:8]
	_, err := pool.Exec(ctx, `DELETE FROM session_index WHERE workspace_id = $1`, ws)
	require.NoError(t, err)

	hub := newBoardLivenessHub(pool)
	const raw = "ses_silent_worker"
	seedLivenessSession(t, pool, ws, raw, "silent-teapot-verifies", 5, false)
	// Baseline the cursor (first observation).
	_ = hub.ObserveAssignees(ctx, board.SessionObservations{Refs: []board.AssigneeRef{{SessionID: raw}}})

	hub.markNudge("nudge-2130-a", raw)

	// The silent turn: every frame it emits, then the count bumps the
	// platform's own delivery and the assistant message landing write.
	silentTurnFrames(hub, ws, raw)
	seedLivenessSession(t, pool, ws, raw, "silent-teapot-verifies", 7, false)

	res := hub.ObserveAssignees(ctx, board.SessionObservations{Refs: []board.AssigneeRef{
		{SessionID: raw, NudgeID: "nudge-2130-a"},
	}})
	require.True(t, res[raw].NudgeMarkKnown, "the mark is held — the ordinal answer is a measurement")
	assert.False(t, res[raw].EventsAfterNudge,
		"BORN-RED (#2130): turn-start/parts frames after the sentinel are not reaction — the auto-started turn is the harness answering itself, not the worker")

	// The contrast: a real tool call after the sentinel IS the reaction.
	hub.markNudge("nudge-2130-a2", raw)
	toolCallFrames(hub, ws, raw)
	res = hub.ObserveAssignees(ctx, board.SessionObservations{Refs: []board.AssigneeRef{
		{SessionID: raw, NudgeID: "nudge-2130-a2"},
	}})
	require.True(t, res[raw].NudgeMarkKnown)
	assert.True(t, res[raw].EventsAfterNudge,
		"a real tool call after the sentinel is the reaction (no regression — the genuinely reacting worker renews)")
}

// TestPin_2130B_EpisodeMovementIsReactionClass — while the ordinal
// question is live (the row carries a nudge), the movement fact is fed
// the reaction class only: the auto-started turn's message-only frames
// (and the count delta) cannot renew through the movement arm either.
// This holds even when THIS process never sent the sentinel (the
// cross-replica shape): the mark is unknown, the movement is
// message-only, and the engine's answer is a fresh re-nudge — never a
// renewal, never a wedge on the unmeasured silence.
func TestPin_2130B_EpisodeMovementIsReactionClass(t *testing.T) {
	pool := livenessPool(t)
	ctx := context.Background()
	ws := "ws-2130b-" + uuid.New().String()[:8]
	_, err := pool.Exec(ctx, `DELETE FROM session_index WHERE workspace_id = $1`, ws)
	require.NoError(t, err)

	hub := newBoardLivenessHub(pool)
	const raw = "ses_quiet_lane"
	seedLivenessSession(t, pool, ws, raw, "quiet-lane-teapot-verifies", 3, false)
	_ = hub.ObserveAssignees(ctx, board.SessionObservations{Refs: []board.AssigneeRef{{SessionID: raw}}})

	// The episode is live but THIS hub never marked the sentinel
	// (another replica sent it).
	silentTurnFrames(hub, ws, raw)
	seedLivenessSession(t, pool, ws, raw, "quiet-lane-teapot-verifies", 5, false)
	res := hub.ObserveAssignees(ctx, board.SessionObservations{Refs: []board.AssigneeRef{
		{SessionID: raw, NudgeID: "nudge-from-the-other-replica"},
	}})
	assert.False(t, res[raw].MovedSinceLastSweep,
		"BORN-RED (#2130): message-only movement does not renew an episode row — the auto-started turn's frames are the harness's own echo")
	assert.False(t, res[raw].NudgeMarkKnown, "this process never sent that sentinel — the silence is unmeasured")

	// Outside an episode the semantics are unchanged: the same
	// message-only frames ARE movement (the #2042 allowlist intact — a
	// streaming worker with no tools still renews when no sentinel is
	// positioned).
	silentTurnFrames(hub, ws, raw)
	res = hub.ObserveAssignees(ctx, board.SessionObservations{Refs: []board.AssigneeRef{{SessionID: raw}}})
	assert.True(t, res[raw].MovedSinceLastSweep,
		"no episode: worker-class frames are movement exactly as before (#2042/#2100 regression guard)")

	// And inside an episode a REAL tool call still moves the row.
	hub.markNudge("nudge-2130-b", raw)
	toolCallFrames(hub, ws, raw)
	res = hub.ObserveAssignees(ctx, board.SessionObservations{Refs: []board.AssigneeRef{
		{SessionID: raw, NudgeID: "nudge-2130-b"},
	}})
	assert.True(t, res[raw].MovedSinceLastSweep,
		"tool-call movement during an episode renews (the working worker is never blinded)")
}

// TestPin_2130_SilentWorkerWedgesWithinOneMeasureWindow — the incident,
// end to end through the PRODUCTION wiring (real engine + production
// hub + production nudger), state-delta pinned. Probe B's exact shape:
// claim, silence, first nudge, the auto-started silent turn (zero tool
// calls, no reply), the measure window elapsing — and the re-entry
// sweep delivers the WEDGE VERDICT, not a renewal. Pre-fix the same
// sweep renews on the silent turn's own events (probe B observed
// 1h50m20s park→wedge; the pin bounds it to one measure window).
func TestPin_2130_SilentWorkerWedgesWithinOneMeasureWindow(t *testing.T) {
	pool := livenessPool(t)
	ctx := context.Background()
	_, err := pool.Exec(ctx, `
		TRUNCATE TABLE board_events, board_transitions, board_dependencies, board_sweeps, tasks, epics, projects
		CASCADE
	`)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `
		INSERT INTO users (id, username, email, password_hash, active, role)
		VALUES ('pin-2130-user', 'pin-2130-user', 'p2130@example.com', 'hash', true, 'user')
		ON CONFLICT (id) DO NOTHING
	`)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `
		INSERT INTO board_config_defaults (user_id, key, value)
		VALUES ('pin-2130-user', 'stagePersonas', '{}'::jsonb)
		ON CONFLICT (user_id, key) DO NOTHING
	`)
	require.NoError(t, err)

	hub := newBoardLivenessHub(pool)
	cfg := board.EngineConfig{
		AttemptsCap:     3,
		LeaseDuration:   time.Hour,
		SweepInterval:   time.Second,
		ThrottleBackoff: time.Hour,
		FailureBackoff:  500 * time.Millisecond,
		DRRQuantum:      1,
	}
	svc := board.NewService(pool, cfg, board.WithLivenessSource(hub))
	owner := board.Actor{Kind: board.ActorUser, UserID: "pin-2130-user", Surface: board.SurfaceREST}

	ws := uuid.New().String()
	_, err = pool.Exec(ctx, `
		INSERT INTO workspaces (id, user_id, name, namespace, created_at, updated_at)
		VALUES ($1::uuid, 'pin-2130-user', $2, 'default', now(), now())`, ws, "ws-"+ws[:8])
	require.NoError(t, err)
	p, err := svc.CreateProject(ctx, owner, board.ProjectInput{
		Name: "proj-pin-2130", TargetWorkspaceID: ws, WorkerSlots: 2, Tags: []string{},
	}, "")
	require.NoError(t, err)
	e, err := svc.CreateEpic(ctx, owner, p.ID, "", board.EpicInput{Title: "ep", Outcome: "ship"}, "")
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `UPDATE epics SET status='active' WHERE id=$1`, e.ID)
	require.NoError(t, err)
	task, err := svc.CreateTask(ctx, owner, e.ID, "", board.TaskInput{
		Title: "silent-worker", Description: "charter", Tags: []string{},
		AcceptanceCriteria: []board.AcceptanceCriterion{{Text: "c1"}},
	}, "")
	require.NoError(t, err)

	c, err := svc.ClaimNext(ctx, "worker-pin-2130", ws)
	require.NoError(t, err)
	require.Equal(t, task.ID, c.TaskID)
	assignee := "ses_silent_" + strings.ReplaceAll(task.ShortID, "-", "_")
	_, err = pool.Exec(ctx, `UPDATE tasks SET assignee_session=$2 WHERE id=$1`, task.ID, assignee)
	require.NoError(t, err)
	seedLivenessSession(t, pool, ws, assignee, "", 2, false)

	var nudges atomicInt
	prodNudger := newBoardNudger(boardScopeFor(pool), &recordingV1Sender{}, hub, nil)
	recon := board.NewReconciler(pool, cfg,
		board.WithLivenessSource(hub),
		board.WithNudgeSender(func(ctx context.Context, sessionID string, p board.NudgePayload) error {
			nudges.add(1)
			return prodNudger(ctx, sessionID, p)
		}),
	)

	// The claimant goes silent; the lease lapses.
	_, err = pool.Exec(ctx, `UPDATE tasks SET lease_expires_at = now() - interval '1 second' WHERE id=$1`, task.ID)
	require.NoError(t, err)
	_, err = recon.Sweep(ctx)
	require.NoError(t, err)
	assert.Equal(t, 1, nudges.get(), "the first lapse sends the FIRST sentinel (the quiet arms own the silent row)")

	// The sentinel is delivered and auto-starts the claimant's turn:
	// probe B's silent turn, transcript-verified shape (zero tool calls,
	// no reply) — plus the message_count bumps the delivery itself and
	// the silent turn's assistant message write.
	silentTurnFrames(hub, ws, assignee)
	seedLivenessSession(t, pool, ws, assignee, "", 4, false)

	// The measure window elapses; the re-entry sweep.
	_, err = pool.Exec(ctx, `UPDATE tasks SET lease_expires_at = now() - interval '1 second' WHERE id=$1`, task.ID)
	require.NoError(t, err)
	_, err = recon.Sweep(ctx)
	require.NoError(t, err)

	var stage, pendingOrigin *string
	require.NoError(t, pool.QueryRow(ctx,
		`SELECT stage::text, pending_origin::text FROM tasks WHERE id=$1`, task.ID).Scan(&stage, &pendingOrigin))
	require.NotNil(t, stage)
	assert.Equal(t, board.StageFailed, *stage,
		"BORN-RED (#2130): the silent turn does not renew — the wedge verdict lands within ONE measure window of the FIRST nudge (~10-20m, not 1h50m)")
	require.NotNil(t, pendingOrigin)
	assert.Equal(t, "escalated", *pendingOrigin, "the wedge verdict's failure shape")
	var assigneeAfter *string
	require.NoError(t, pool.QueryRow(ctx, `SELECT assignee_session FROM tasks WHERE id=$1`, task.ID).Scan(&assigneeAfter))
	assert.Nil(t, assigneeAfter, "the wedge cleared the dead claim")
}

// TestPin_2130_ToolCallWorkerRenewsNoRegression — the contrast arm of
// the acceptance pin: a worker that answers the sentinel with a REAL
// tool call (the nudge contract's own first move — board_heartbeat, or
// any productive tool) renews at the re-entry sweep exactly as before.
func TestPin_2130_ToolCallWorkerRenewsNoRegression(t *testing.T) {
	pool := livenessPool(t)
	ctx := context.Background()
	_, err := pool.Exec(ctx, `
		TRUNCATE TABLE board_events, board_transitions, board_dependencies, board_sweeps, tasks, epics, projects
		CASCADE
	`)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `
		INSERT INTO users (id, username, email, password_hash, active, role)
		VALUES ('pin-2130-user2', 'pin-2130-user2', 'p2130b@example.com', 'hash', true, 'user')
		ON CONFLICT (id) DO NOTHING
	`)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `
		INSERT INTO board_config_defaults (user_id, key, value)
		VALUES ('pin-2130-user2', 'stagePersonas', '{}'::jsonb)
		ON CONFLICT (user_id, key) DO NOTHING
	`)
	require.NoError(t, err)

	hub := newBoardLivenessHub(pool)
	cfg := board.EngineConfig{
		AttemptsCap:     3,
		LeaseDuration:   time.Hour,
		SweepInterval:   time.Second,
		ThrottleBackoff: time.Hour,
		FailureBackoff:  500 * time.Millisecond,
		DRRQuantum:      1,
	}
	svc := board.NewService(pool, cfg, board.WithLivenessSource(hub))
	owner := board.Actor{Kind: board.ActorUser, UserID: "pin-2130-user2", Surface: board.SurfaceREST}

	ws := uuid.New().String()
	_, err = pool.Exec(ctx, `
		INSERT INTO workspaces (id, user_id, name, namespace, created_at, updated_at)
		VALUES ($1::uuid, 'pin-2130-user2', $2, 'default', now(), now())`, ws, "ws-"+ws[:8])
	require.NoError(t, err)
	p, err := svc.CreateProject(ctx, owner, board.ProjectInput{
		Name: "proj-pin-2130b", TargetWorkspaceID: ws, WorkerSlots: 2, Tags: []string{},
	}, "")
	require.NoError(t, err)
	e, err := svc.CreateEpic(ctx, owner, p.ID, "", board.EpicInput{Title: "ep", Outcome: "ship"}, "")
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `UPDATE epics SET status='active' WHERE id=$1`, e.ID)
	require.NoError(t, err)
	task, err := svc.CreateTask(ctx, owner, e.ID, "", board.TaskInput{
		Title: "reacting-worker", Description: "charter", Tags: []string{},
		AcceptanceCriteria: []board.AcceptanceCriterion{{Text: "c1"}},
	}, "")
	require.NoError(t, err)

	c, err := svc.ClaimNext(ctx, "worker-pin-2130b", ws)
	require.NoError(t, err)
	require.Equal(t, task.ID, c.TaskID)
	assignee := "ses_reacting_" + strings.ReplaceAll(task.ShortID, "-", "_")
	_, err = pool.Exec(ctx, `UPDATE tasks SET assignee_session=$2 WHERE id=$1`, task.ID, assignee)
	require.NoError(t, err)
	seedLivenessSession(t, pool, ws, assignee, "", 2, false)

	var nudges atomicInt
	prodNudger := newBoardNudger(boardScopeFor(pool), &recordingV1Sender{}, hub, nil)
	recon := board.NewReconciler(pool, cfg,
		board.WithLivenessSource(hub),
		board.WithNudgeSender(func(ctx context.Context, sessionID string, p board.NudgePayload) error {
			nudges.add(1)
			return prodNudger(ctx, sessionID, p)
		}),
	)

	_, err = pool.Exec(ctx, `UPDATE tasks SET lease_expires_at = now() - interval '1 second' WHERE id=$1`, task.ID)
	require.NoError(t, err)
	_, err = recon.Sweep(ctx)
	require.NoError(t, err)
	assert.Equal(t, 1, nudges.get(), "the sentinel goes out on the lapse")

	// The worker answers with a real tool call (the auto-started turn's
	// turn-start frames ride along too — they are neither needed nor
	// harmful).
	silentTurnFrames(hub, ws, assignee)
	toolCallFrames(hub, ws, assignee)

	_, err = pool.Exec(ctx, `UPDATE tasks SET lease_expires_at = now() - interval '1 second' WHERE id=$1`, task.ID)
	require.NoError(t, err)
	_, err = recon.Sweep(ctx)
	require.NoError(t, err)

	var stage, nudgeID *string
	var leaseUntil *time.Time
	require.NoError(t, pool.QueryRow(ctx,
		`SELECT stage::text, nudge_id::text, lease_expires_at FROM tasks WHERE id=$1`, task.ID).Scan(&stage, &nudgeID, &leaseUntil))
	require.NotNil(t, stage)
	assert.Equal(t, board.StageInProgress, *stage, "the genuinely reacting worker renews (no regression)")
	assert.Nil(t, nudgeID, "the renewal cleared the sentinel")
	require.NotNil(t, leaseUntil)
	assert.True(t, leaseUntil.After(time.Now()), "the renewal extended the lease")
}
