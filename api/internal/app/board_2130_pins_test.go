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
// POST-0073 LANE 3 RE-PINS (the demotion's named behavior changes —
// the design's pin-survival ruling: "re-pin with a named reason"):
// the hub's ordinal answer (markNudge/NudgeMarkKnown/EventsAfter-
// Nudge) and movement delta (MovedSinceLastSweep — cursors +
// baselines) are DELETED from the production source, so the source-
// level 2130-A/2130-B pins re-pin to the DELETION POSTURE — the
// production source answers NEITHER the ordinal question NOR any
// movement delta, whatever frames flow; the #2130 semantics live on
// engine-side (the v3 store ordinal counts TOOL-parts only, §3.4) and
// in the seam contract (fake sources; pkg/board's fake-source pins).
// The end-to-end incident pin is UNCHANGED (the silent worker wedges
// within one measure window — stronger now: NOTHING renews it); the
// contrast arm re-keys to the RESPONSE channel (board_heartbeat) —
// the movement-renewal that used to carry it is the deleted class.
//
//	2130-A   the deletion posture: frames of every class (message,
//	         tool) and count bumps answer NOTHING — the observation's
//	         renewal-shaped fields stay false; the wall-clock QuietFor
//	         duty survives (#2047).
//	2130-B   the incident, end to end through the PRODUCTION wiring
//	         (real engine + production hub + production nudger): the
//	         probe-B silent worker wedges within ONE measure window of
//	         its FIRST nudge; the ANSWERING worker (board_heartbeat —
//	         the nudge contract's first move) renews on the response
//	         channel (no regression).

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

// TestPin_2130A_ProductionSourceAnswersNoRenewalFacts — the
// post-lane-3 deletion posture, re-pinned with the named reason
// (0073 §4: the ordinal answer and the movement delta are deleted,
// not suppressed). Whatever frames flow — the auto-started turn's
// message-only shape, a real TOOL call — and whatever the DB count
// bumps, the production observation answers NEITHER the ordinal
// question (NudgeMarkKnown/EventsAfterNudge: no marks exist to know)
// NOR the movement delta (MovedSinceLastSweep: no cursors exist to
// differ). The #2130 semantics live on engine-side (the v3 store
// ordinal — presence.reaction_seq counts TOOL-parts only) and in the
// seam contract (pkg/board's fake-source pins). The #2047 quiet duty
// is the surviving leg: the frames still stamp the wall clock.
func TestPin_2130A_ProductionSourceAnswersNoRenewalFacts(t *testing.T) {
	pool := livenessPool(t)
	ctx := context.Background()
	ws := "ws-2130a-" + uuid.New().String()[:8]
	_, err := pool.Exec(ctx, `DELETE FROM session_index WHERE workspace_id = $1`, ws)
	require.NoError(t, err)

	hub := newBoardLivenessHub(pool)
	const raw = "ses_silent_worker"
	seedLivenessSession(t, pool, ws, raw, "silent-teapot-verifies", 5, false)
	_ = hub.ObserveAssignees(ctx, board.SessionObservations{Refs: []board.AssigneeRef{{SessionID: raw}}})

	// Re-pinned baseline (lane 3, named reason): the worker wall-clock
	// index is FRAME-stamped — the deleted first-observation baseline
	// was the old stamp writer, and a bare ObserveAssignees stamps
	// nothing. One frame batch seeds the clock; the sleep makes the
	// baseline PROVABLY stale (≥25ms) while the refresh read below
	// carries NO SQL in its measured gap (the deterministic shape the
	// review's round 1 demanded — a timing-margin race against
	// containerside SQL latency is a flake, and a flaky pin gates
	// nothing).
	silentTurnFrames(hub, ws, raw)
	time.Sleep(25 * time.Millisecond)
	quietBefore, okBefore := hub.QuietFor(raw)
	require.True(t, okBefore, "the worker index holds the frame-stamped clock")

	// The silent turn: every frame it emits, then the count bumps the
	// platform's own delivery and the assistant message landing write.
	silentTurnFrames(hub, ws, raw)
	seedLivenessSession(t, pool, ws, raw, "silent-teapot-verifies", 7, false)

	res := hub.ObserveAssignees(ctx, board.SessionObservations{Refs: []board.AssigneeRef{
		{SessionID: raw, NudgeID: "nudge-2130-a"},
	}})
	assert.False(t, res[raw].NudgeMarkKnown,
		"BORN-RED (#2130 re-pinned, lane 3): the production source holds no ordinal marks — the nudge stamp's anchor is the STORE column (tasks.nudge_reaction_seq)")
	assert.False(t, res[raw].EventsAfterNudge,
		"the production source never answers the ordinal question — the v3 consult's reaction rung answers it store-side")
	assert.False(t, res[raw].MovedSinceLastSweep,
		"the production source never answers the movement delta — the #2132 renewal class is structurally gone (design §4's deletion row)")
	require.True(t, res[raw].Observed, "the ABSOLUTE facts survive: membership is still answered")
	require.True(t, res[raw].Exists, "the dead-evidence leg is unchanged")

	// The contrast: a real tool call ALSO answers nothing here — its
	// reaction credit lives in the store ordinal (the agentd fold's
	// reaction_seq), never in this process. The refresh read rides
	// WITH the frame — no SQL between the stamp and the measurement,
	// so quietAfter is in-process-µs against a baseline that is
	// structurally ≥25ms (deterministic by construction).
	toolCallFrames(hub, ws, raw)
	quietAfter, okAfter := hub.QuietFor(raw)
	require.True(t, okAfter)
	assert.Less(t, quietAfter, quietBefore,
		"the frames still stamp the QuietFor clock — the advisory duty survived the deletion (design §2)")
	seedLivenessSession(t, pool, ws, raw, "silent-teapot-verifies", 9, false)
	res = hub.ObserveAssignees(ctx, board.SessionObservations{Refs: []board.AssigneeRef{
		{SessionID: raw, NudgeID: "nudge-2130-a2"},
	}})
	assert.False(t, res[raw].MovedSinceLastSweep,
		"tool frames answer no movement delta either — the reacting worker's renewal is the response channel (board_heartbeat) and, under v3, the store ordinal")
	assert.False(t, res[raw].EventsAfterNudge, "no ordinal marks exist — the question is the store's alone")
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
	prodNudger := newBoardNudger(boardScopeFor(pool), &recordingV1Sender{}, nil, nil)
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

// TestPin_2130_AnsweringWorkerRenewsOnResponseChannel — the contrast
// arm of the acceptance pin, re-keyed by lane 3 with the named reason
// (the movement-renewal that used to carry it is the DELETED class):
// a worker that answers the sentinel on the nudge contract's own
// first move — board_heartbeat, the RESPONSE channel — renews at the
// re-entry sweep exactly as before. The frames the answering turn
// emits renew NOTHING by themselves (the deletion posture pinned
// end-to-end); the renewal is the response, not the movement.
func TestPin_2130_AnsweringWorkerRenewsOnResponseChannel(t *testing.T) {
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
	prodNudger := newBoardNudger(boardScopeFor(pool), &recordingV1Sender{}, nil, nil)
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

	// The worker answers on the RESPONSE channel — board_heartbeat,
	// the nudge contract's first move (the turn's own frames ride
	// along: post-lane-3 they renew NOTHING by themselves — the
	// movement delta class is deleted; the renewal below must be the
	// response arm's, and the frames' absence would not change it).
	silentTurnFrames(hub, ws, assignee)
	toolCallFrames(hub, ws, assignee)
	worker := board.Actor{Kind: board.ActorUser, UserID: "pin-2130-user2", Surface: board.SurfaceAgent, ClaimToken: c.ClaimToken}
	_, err = svc.Heartbeat(ctx, worker, "", task.ShortID, time.Now())
	require.NoError(t, err)

	// The response renewed in place — asserted at the HANDLER's own
	// write (re-pinned by lane 3, named reason: the old pin read the
	// post-SWEEP row, where the deleted movement-renewal had done the
	// work; now the sweep's honest quiet arms re-open the episode, so
	// the renewal's proof belongs here).
	var stage, nudgeID *string
	var leaseUntil *time.Time
	require.NoError(t, pool.QueryRow(ctx,
		`SELECT stage::text, nudge_id::text, lease_expires_at FROM tasks WHERE id=$1`, task.ID).Scan(&stage, &nudgeID, &leaseUntil))
	require.NotNil(t, stage)
	assert.Equal(t, board.StageInProgress, *stage, "the answering worker renews on the response channel (no regression)")
	assert.Nil(t, nudgeID, "the response consumed the sentinel slot")
	require.NotNil(t, leaseUntil)
	assert.True(t, leaseUntil.After(time.Now()), "the response arm extended the lease")

	// The re-lapse: the answering turn's frames renew NOTHING (the
	// deletion posture, end-to-end) — the movement renewal that used
	// to eat this nudge is the deleted class, so the honest quiet arms
	// re-open the episode with a FRESH sentinel.
	_, err = pool.Exec(ctx, `UPDATE tasks SET lease_expires_at = now() - interval '1 second' WHERE id=$1`, task.ID)
	require.NoError(t, err)
	_, err = recon.Sweep(ctx)
	require.NoError(t, err)
	assert.Equal(t, 2, nudges.get(), "the re-lapse sends a fresh sentinel — no movement renewal eats it")
	var nudge2 *string
	require.NoError(t, pool.QueryRow(ctx,
		`SELECT nudge_id::text FROM tasks WHERE id=$1`, task.ID).Scan(&nudge2))
	assert.NotNil(t, nudge2, "the fresh sentinel is armed — the episode re-opened")
	require.NoError(t, pool.QueryRow(ctx,
		`SELECT stage::text FROM tasks WHERE id=$1`, task.ID).Scan(&stage))
	assert.Equal(t, board.StageInProgress, *stage, "the nudge is never a verdict")
}
