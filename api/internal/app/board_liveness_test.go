// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package app

// board_liveness_test.go — the seamless-lease opencode adapter's pins.
//
// Unit legs (no PG): the sentinel message contract (the agentmessage-v1
// grammar's additive lease-nudge keys + the surgical prose — owner
// ruling: "do NOT restart; assess; advance or declare failed"), the
// frame-index/nudge-mark arithmetic, and the nudger's delivery through
// the V1 sender seam with the send-mark recorded BEFORE delivery.
//
// Integration legs (PG-gated, the phrase-bounce pattern): the
// session_index honesty mapping (dead-evidence vs no-evidence), the DB
// movement delta, the ordinal answer's reaction leg (post-#2130: a
// TOOL part after the send-mark — turn-start frames and message_count
// deltas are message-only non-response, never an answer), and the
// DECISIVE production-wiring pin — a real board.Reconciler + the
// production hub where a TOOL-PART START frame keeps a claimed,
// lease-expired row in_progress (the live incident's exact shape: a
// worker mid-command longer than the lease window does not lapse).

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/lenaxia/llmsafespaces/api/internal/testharness"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	abiv1 "github.com/lenaxia/llmsafespaces/pkg/abi/v1"
	"github.com/lenaxia/llmsafespaces/pkg/board"
	"github.com/lenaxia/llmsafespaces/pkg/session"
)

// --- Unit: the sentinel message ---------------------------------------------

func TestLeaseNudgeText_SentinelGrammarAndProse(t *testing.T) {
	p := board.NudgePayload{NudgeID: "nudge-1234", TaskID: "task-uuid", TaskShortID: "tsk-quiet-worker"}
	text := leaseNudgeText(p.TaskShortID, p)

	lines := strings.SplitN(text, "\n", 2)
	require.Len(t, lines, 2, "sentinel line + prose")

	// The v1 marker line: prefix, one-line JSON, suffix.
	require.True(t, strings.HasPrefix(lines[0], "<!-- lsp:agent-message-v1 {"), "v1 prefix")
	require.True(t, strings.HasSuffix(lines[0], " -->"), "v1 suffix")
	payload := strings.TrimSuffix(strings.TrimPrefix(lines[0], "<!-- lsp:agent-message-v1 "), " -->")
	var sent leaseNudgeSentinel
	require.NoError(t, json.Unmarshal([]byte(payload), &sent))
	assert.Equal(t, "lease-nudge", sent.Mode)
	assert.Equal(t, "tsk-quiet-worker", sent.TaskID)
	assert.Equal(t, "nudge-1234", sent.NudgeID)
	assert.Equal(t, "respond|advance|fail", sent.Expects)

	// The full nudge contract (item 6 amendment, verbatim intent):
	// RESPOND first via board_heartbeat, then continue / advance /
	// declare failure — never restart.
	assert.Contains(t, lines[1], "First RESPOND (call board_heartbeat once, with your claimToken)",
		"the response instruction leads")
	assert.Contains(t, lines[1], "respond before running any long command",
		"the worker is told to clear the wedge clock FIRST")
	assert.Contains(t, lines[1], "continue working if there is more work to do")
	assert.Contains(t, lines[1], "board_move_stage")
	assert.Contains(t, lines[1], "declare it failed")
	assert.Contains(t, lines[1], "Do NOT restart")
	assert.Contains(t, lines[1], "tsk-quiet-worker", "the prose names the task")
}

// --- Unit: the frame index + nudge marks (no PG) ------------------------------

func TestLeaseLivenessHub_FrameIndexNoPoolIsNoEvidence(t *testing.T) {
	hub := newBoardLivenessHub(nil)
	hub.ObserveFrame("ws", &abiv1.Event{
		Type: abiv1.EventType_EVENT_TYPE_PART_START,
		// internal = the raw harness id the board stores as assignee
		SessionId:         "florid-teapot-verifies",
		InternalSessionId: "ses_raw_worker_1",
	})
	res := hub.ObserveAssignees(context.Background(), board.SessionObservations{Refs: []board.AssigneeRef{{SessionID: "ses_raw_worker_1"}}})
	o, ok := res["ses_raw_worker_1"]
	require.True(t, ok)
	assert.False(t, o.Observed, "no pool → no-evidence for every ref (never death)")
	assert.False(t, o.MovedSinceLastSweep)
	assert.False(t, o.Exists)
}

func TestLeaseLivenessHub_NilObserverAndEmptyBatch(t *testing.T) {
	hub := newBoardLivenessHub(nil)
	hub.ObserveFrame("ws", nil) // must not panic
	res := hub.ObserveAssignees(context.Background(), board.SessionObservations{})
	assert.Empty(t, res)
}

// --- Unit: the nudger (fake V1 sender) ---------------------------------------

type recordingV1Sender struct {
	mu    sync.Mutex
	sent  []recordedSend
	resps []error // one per send, cycling when shorter
}

type recordedSend struct {
	userID, workspaceID, sessionID, text string
}

func (f *recordingV1Sender) ResolveSessionRef(_ context.Context, _, ref string) (string, error) {
	return ref, nil // raw passthrough (the comms pins cover resolution)
}

func (f *recordingV1Sender) Send(_ context.Context, userID, workspaceID, sessionID, text string, _ session.SendOpts) (*session.Message, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sent = append(f.sent, recordedSend{userID, workspaceID, sessionID, text})
	if len(f.resps) > 0 {
		if err := f.resps[(len(f.sent)-1)%len(f.resps)]; err != nil {
			return nil, err
		}
	}
	return &session.Message{}, nil
}

func (f *recordingV1Sender) Abort(context.Context, string, string, string) error { return nil }

func (f *recordingV1Sender) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.sent)
}

func TestLeaseNudger_DeliversSentinelAndMarksBeforeDelivery(t *testing.T) {
	hub := newBoardLivenessHub(nil)
	sender := &recordingV1Sender{}
	scope := func(context.Context, string) (string, string, error) { return "user-1", "ws-1", nil }
	nudger := newBoardNudger(scope, sender, hub, nil)

	p := board.NudgePayload{NudgeID: "n-1", TaskID: "task-9", TaskShortID: "tsk-x"}
	err := nudger(context.Background(), "ses_worker", p)
	require.NoError(t, err)

	require.Equal(t, 1, sender.count())
	s := sender.sent[0]
	assert.Equal(t, "user-1", s.userID, "scope resolution feeds the adapter addressing")
	assert.Equal(t, "ws-1", s.workspaceID)
	assert.Equal(t, "ses_worker", s.sessionID)
	assert.Contains(t, s.text, `"nudgeId":"n-1"`, "the delivered message carries the ordinal anchor")

	// The send-mark exists the moment delivery has been attempted —
	// the observe path can answer the ordinal question for this nudge.
	hub.mu.Lock()
	_, marked := hub.nudges["n-1"]
	hub.mu.Unlock()
	assert.True(t, marked, "the send-mark is recorded before delivery")
}

func TestLeaseNudger_ScopeErrorIsTheSeamError(t *testing.T) {
	hub := newBoardLivenessHub(nil)
	sender := &recordingV1Sender{}
	scope := func(context.Context, string) (string, string, error) { return "", "", context.DeadlineExceeded }
	nudger := newBoardNudger(scope, sender, hub, nil)
	err := nudger(context.Background(), "ses_worker", board.NudgePayload{NudgeID: "n-2", TaskID: "t"})
	require.Error(t, err, "a nudge that could not be attempted reports it (the engine's wall-clock fall-back keys on this)")
	assert.Zero(t, sender.count())
}

// --- Integration (PG): the honesty mapping + deltas ---------------------------

func livenessPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	// Through the testharness (the repo's integration-test contract):
	// skips when Postgres is unreachable, and — the reason this helper
	// no longer constructs its own pool — applies migrations when the
	// shared test DB's schema is not current. A bare pgxpool.New left
	// these tests reading whatever schema happened to be on the DB; a
	// stale DB (e.g. pre-000059) failed every epics write with
	// SQLSTATE 42703 instead of skipping or self-healing.
	h := testharness.New(t)
	return h.Pool()
}

func seedLivenessSession(t *testing.T, pool *pgxpool.Pool, workspace, raw, phrase string, count int, deleted bool) {
	t.Helper()
	_, err := pool.Exec(context.Background(), `
		INSERT INTO session_index (workspace_id, session_id, short_id, message_count, updated_at, deleted_at)
		VALUES ($1, $2, NULLIF($3,''), $4, now(), CASE WHEN $5 THEN now() ELSE NULL END)
		ON CONFLICT (workspace_id, session_id) DO UPDATE SET
		  message_count = EXCLUDED.message_count, deleted_at = EXCLUDED.deleted_at`,
		workspace, raw, phrase, count, deleted)
	require.NoError(t, err)
}

func TestIntegrationLeaseLiveness_HonestyMappingAndDeltas(t *testing.T) {
	pool := livenessPool(t)
	ctx := context.Background()
	_, err := pool.Exec(ctx, `DELETE FROM session_index WHERE workspace_id = 'ws-lease-liveness'`)
	require.NoError(t, err)

	hub := newBoardLivenessHub(pool)
	seedLivenessSession(t, pool, "ws-lease-liveness", "ses_alive", "alive-teapot-verifies", 3, false)
	seedLivenessSession(t, pool, "ws-lease-liveness", "ses_dead", "dead-teapot-verifies", 1, true)

	res := hub.ObserveAssignees(context.Background(), board.SessionObservations{Refs: []board.AssigneeRef{
		{SessionID: "ses_alive"},
		{SessionID: "ses_dead"},
		{SessionID: "ses_never_indexed"},
	}})

	alive := res["ses_alive"]
	assert.True(t, alive.Observed)
	assert.True(t, alive.Exists)
	assert.False(t, alive.MovedSinceLastSweep, "first observation: the DB baseline starts now")

	deadObs := res["ses_dead"]
	assert.True(t, deadObs.Observed)
	assert.False(t, deadObs.Exists, "a soft-deleted row is dead-evidence")
	assert.False(t, deadObs.MovedSinceLastSweep)

	absent := res["ses_never_indexed"]
	assert.False(t, absent.Observed, "an unindexed session is NO-evidence, never death")

	// The DB delta leg: a message lands between sweeps → movement.
	seedLivenessSession(t, pool, "ws-lease-liveness", "ses_alive", "alive-teapot-verifies", 4, false)
	res = hub.ObserveAssignees(context.Background(), board.SessionObservations{Refs: []board.AssigneeRef{{SessionID: "ses_alive"}}})
	assert.True(t, res["ses_alive"].MovedSinceLastSweep, "message_count delta is renewal evidence")

	// The frame leg beats the DB: no DB change, but a tool-part frame.
	hub.ObserveFrame("ws-lease-liveness", &abiv1.Event{
		Type:              abiv1.EventType_EVENT_TYPE_PART_START,
		InternalSessionId: "ses_alive",
	})
	res = hub.ObserveAssignees(context.Background(), board.SessionObservations{Refs: []board.AssigneeRef{{SessionID: "ses_alive"}}})
	assert.True(t, res["ses_alive"].MovedSinceLastSweep, "a PART_START frame alone is renewal evidence (tool-call START)")
}

func TestIntegrationLeaseLiveness_OrdinalAnswerBothLegs(t *testing.T) {
	pool := livenessPool(t)
	ctx := context.Background()
	_, err := pool.Exec(ctx, `DELETE FROM session_index WHERE workspace_id = 'ws-lease-liveness-ordinal'`)
	require.NoError(t, err)

	hub := newBoardLivenessHub(pool)
	seedLivenessSession(t, pool, "ws-lease-liveness-ordinal", "ses_quiet", "quiet-teapot-verifies", 2, false)
	// Baseline the cursor (first observation is the baseline).
	_ = hub.ObserveAssignees(context.Background(), board.SessionObservations{Refs: []board.AssigneeRef{{SessionID: "ses_quiet"}}})

	// The sentinel goes out; its send-mark anchors the ordinal question.
	hub.markNudge("nudge-A", "ses_quiet")

	// Leg 1 — #2130 FLIP: a turn-start frame after the mark is NOT an
	// answer. A delivered nudge auto-starts the claimant's turn, and the
	// message shell that admission emits is the harness answering
	// itself — pre-fix this read as post-sentinel activity and renewed
	// the silent worker for +45m per cycle (probe B: 1h50m20s
	// park→wedge instead of one measure window).
	hub.ObserveFrame("ws-lease-liveness-ordinal", &abiv1.Event{
		Type:              abiv1.EventType_EVENT_TYPE_MESSAGE_START,
		InternalSessionId: "ses_quiet",
	})
	res := hub.ObserveAssignees(context.Background(), board.SessionObservations{Refs: []board.AssigneeRef{
		{SessionID: "ses_quiet", NudgeID: "nudge-A"},
	}})
	assert.False(t, res["ses_quiet"].EventsAfterNudge,
		"turn-start alone is not reaction (#2130): the auto-started turn's own events are not the worker answering")

	// The contrast leg: a TOOL part after the mark IS the answer.
	hub.markNudge("nudge-A2", "ses_quiet")
	hub.ObserveFrame("ws-lease-liveness-ordinal", &abiv1.Event{
		Type:              abiv1.EventType_EVENT_TYPE_PART_START,
		InternalSessionId: "ses_quiet",
		Part: &abiv1.Part{Type: abiv1.PartType_PART_TYPE_TOOL,
			Payload: &abiv1.Part_Tool{Tool: &abiv1.ToolPart{CallId: "c1", Name: "board_heartbeat"}}},
	})
	res = hub.ObserveAssignees(context.Background(), board.SessionObservations{Refs: []board.AssigneeRef{
		{SessionID: "ses_quiet", NudgeID: "nudge-A2"},
	}})
	assert.True(t, res["ses_quiet"].EventsAfterNudge,
		"a TOOL part after the send-mark is post-sentinel reaction — the genuinely reacting worker renews")

	// A FRESH episode with no post-sentinel anything: the wedge shape.
	seedLivenessSession(t, pool, "ws-lease-liveness-ordinal", "ses_wedge", "wedge-teapot-verifies", 5, false)
	_ = hub.ObserveAssignees(context.Background(), board.SessionObservations{Refs: []board.AssigneeRef{{SessionID: "ses_wedge"}}})
	hub.markNudge("nudge-B", "ses_wedge")
	res = hub.ObserveAssignees(context.Background(), board.SessionObservations{Refs: []board.AssigneeRef{
		{SessionID: "ses_wedge", NudgeID: "nudge-B"},
	}})
	assert.False(t, res["ses_wedge"].EventsAfterNudge, "silence after a positioned sentinel (the wedge verdict's input)")

	// Leg 2 — #2130 FLIP: the DB count delta is RETIRED from the
	// ordinal question. The platform's own delivery lands the sentinel
	// as a user message (and the silent turn's assistant message lands
	// after it), so "message_count above the at-send snapshot" was
	// always the echo, never the answer — message-only non-response
	// reaches the quiet arms on the first sentinel. (The count remains
	// the MOVEMENT delta's durable leg for rows with no live sentinel.)
	seedLivenessSession(t, pool, "ws-lease-liveness-ordinal", "ses_wedge", "wedge-teapot-verifies", 6, false)
	res = hub.ObserveAssignees(context.Background(), board.SessionObservations{Refs: []board.AssigneeRef{
		{SessionID: "ses_wedge", NudgeID: "nudge-B"},
	}})
	assert.False(t, res["ses_wedge"].EventsAfterNudge,
		"message_count above the at-send snapshot is message-only evidence — not a reaction (#2130)")
}

// TestIntegrationLeaseLiveness_BusyGateLeg pins the hub's busy leg
// (2026-10-29 live-fire): the consumer's derived-busy truth fills
// AssigneeObservation.Busy — honored only for a live row this process
// has SEEN a frame for (the PART_START that flipped busy also stamps
// the frame index; busy-with-no-frame-ever is distrusted), never for a
// deleted row, and never when the source is unwired or unknown.
func TestIntegrationLeaseLiveness_BusyGateLeg(t *testing.T) {
	pool := livenessPool(t)
	ctx := context.Background()
	_, err := pool.Exec(ctx, `DELETE FROM session_index WHERE workspace_id = 'ws-lease-busy'`)
	require.NoError(t, err)

	var busyCalls []string
	var sayBusy = true
	hub := newBoardLivenessHub(pool)
	hub.SetBusySource(func(workspaceID, harnessSessionID string) (bool, bool) {
		busyCalls = append(busyCalls, workspaceID+"/"+harnessSessionID)
		if harnessSessionID == "ses_unknown_to_gate" {
			return false, false
		}
		return sayBusy, true
	})

	seedLivenessSession(t, pool, "ws-lease-busy", "ses_mid_turn", "mid-turn-teapot-verifies", 2, false)
	seedLivenessSession(t, pool, "ws-lease-busy", "ses_no_frame", "no-frame-teapot-verifies", 2, false)
	seedLivenessSession(t, pool, "ws-lease-busy", "ses_unknown_to_gate", "unknown-gate-teapot-verifies", 2, false)
	seedLivenessSession(t, pool, "ws-lease-busy", "ses_dead_busy", "dead-busy-teapot-verifies", 2, true)

	// Frames for ses_mid_turn and ses_unknown_to_gate only — the
	// tool-call STARTs that would flip the gate's derived truth also
	// stamp this index. ses_no_frame gets NOTHING (the distrust arm).
	hub.ObserveFrame("ws-lease-busy", &abiv1.Event{
		Type:              abiv1.EventType_EVENT_TYPE_PART_START,
		InternalSessionId: "ses_mid_turn",
	})
	hub.ObserveFrame("ws-lease-busy", &abiv1.Event{
		Type:              abiv1.EventType_EVENT_TYPE_PART_START,
		InternalSessionId: "ses_unknown_to_gate",
	})

	res := hub.ObserveAssignees(ctx, board.SessionObservations{Refs: []board.AssigneeRef{
		{SessionID: "ses_mid_turn"},
		{SessionID: "ses_no_frame"},
		{SessionID: "ses_unknown_to_gate"},
		{SessionID: "ses_dead_busy"},
	}})

	assert.True(t, res["ses_mid_turn"].Busy, "mid-turn truth honored for a frame-seen live session")
	assert.False(t, res["ses_no_frame"].Busy, "busy-with-no-frame-ever is distrusted (the safe direction)")
	assert.False(t, res["ses_unknown_to_gate"].Busy, "an unknown answer (ok=false) is never busy")
	assert.False(t, res["ses_dead_busy"].Busy, "a deleted row never reports busy")

	// The consult is scoped (the gate lookup needs the workspace) and
	// only ever asked for live, frame-seen sessions.
	require.Contains(t, busyCalls, "ws-lease-busy/ses_mid_turn")
	require.Contains(t, busyCalls, "ws-lease-busy/ses_unknown_to_gate",
		"the frame-seen unknown session IS consulted — its answer is unknown, not busy")
	require.NotContains(t, busyCalls, "ws-lease-busy/ses_no_frame",
		"the frame-distrusted session never spends a consult")
	require.NotContains(t, busyCalls, "ws-lease-busy/ses_dead_busy",
		"the dead row never spends a consult")

	// Truth flips idle: Busy clears with it.
	sayBusy = false
	res = hub.ObserveAssignees(ctx, board.SessionObservations{Refs: []board.AssigneeRef{{SessionID: "ses_mid_turn"}}})
	assert.False(t, res["ses_mid_turn"].Busy)

	// Unwired (nil) is inert — today's semantics verbatim.
	hub2 := newBoardLivenessHub(pool)
	hub2.ObserveFrame("ws-lease-busy", &abiv1.Event{
		Type:              abiv1.EventType_EVENT_TYPE_PART_START,
		InternalSessionId: "ses_mid_turn",
	})
	res = hub2.ObserveAssignees(ctx, board.SessionObservations{Refs: []board.AssigneeRef{{SessionID: "ses_mid_turn"}}})
	assert.False(t, res["ses_mid_turn"].Busy, "no busy source wired: Busy stays false (the inert contract)")
}

// TestIntegrationLeaseLiveness_ProductionWiring_BusyWorkerNeverWedges —
// the DECISIVE busy-gate pin (the live-fire's exact shape): a claimed
// row whose lease has expired, quiet on the frame stream for a FULL
// nudge episode (sentinel positioned, nothing after it), where the busy
// source says MID-TURN — the row renews, not wedges. The turn ends and
// a full window of true silence follows: only then the verdict.
func TestIntegrationLeaseLiveness_ProductionWiring_BusyWorkerNeverWedges(t *testing.T) {
	pool := livenessPool(t)
	ctx := context.Background()
	_, err := pool.Exec(ctx, `
		TRUNCATE TABLE board_events, board_transitions, board_dependencies, board_sweeps, tasks, epics, projects
		CASCADE
	`)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `
		INSERT INTO users (id, username, email, password_hash, active, role)
		VALUES ('lease-busy-user', 'lease-busy-user', 'lb@example.com', 'hash', true, 'user')
		ON CONFLICT (id) DO NOTHING
	`)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `
		INSERT INTO board_config_defaults (user_id, key, value)
		VALUES ('lease-busy-user', 'stagePersonas', '{}'::jsonb)
		ON CONFLICT (user_id, key) DO NOTHING
	`)
	require.NoError(t, err)

	var midTurn atomicBool
	hub := newBoardLivenessHub(pool)
	hub.SetBusySource(func(_, _ string) (bool, bool) {
		return midTurn.get(), true
	})

	cfg := board.EngineConfig{
		AttemptsCap:     3,
		LeaseDuration:   200 * time.Millisecond,
		ThrottleBackoff: time.Hour,
		FailureBackoff:  500 * time.Millisecond,
		DRRQuantum:      1,
		SweepInterval:   time.Second,
	}
	svc := board.NewService(pool, cfg, board.WithLivenessSource(hub))
	owner := board.Actor{Kind: board.ActorUser, UserID: "lease-busy-user", Surface: board.SurfaceREST}

	ws := uuid.New().String()
	_, err = pool.Exec(ctx, `
		INSERT INTO workspaces (id, user_id, name, namespace, created_at, updated_at)
		VALUES ($1::uuid, 'lease-busy-user', $2, 'default', now(), now())`, ws, "ws-"+ws[:8])
	require.NoError(t, err)
	p, err := svc.CreateProject(ctx, owner, board.ProjectInput{
		Name: "proj-lease-busy", TargetWorkspaceID: ws, WorkerSlots: 2, Tags: []string{},
	}, "")
	require.NoError(t, err)
	e, err := svc.CreateEpic(ctx, owner, p.ID, "", board.EpicInput{Title: "ep", Outcome: "ship"}, "")
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `UPDATE epics SET status='active' WHERE id=$1`, e.ID)
	require.NoError(t, err)
	task, err := svc.CreateTask(ctx, owner, e.ID, "", board.TaskInput{
		Title: "sleep-poll", Description: "charter", Tags: []string{},
		AcceptanceCriteria: []board.AcceptanceCriterion{{Text: "c1"}},
	}, "")
	require.NoError(t, err)

	c, err := svc.ClaimNext(ctx, "worker-busy", ws)
	require.NoError(t, err)
	require.Equal(t, task.ID, c.TaskID)
	assignee := "ses_sleeppoll_" + strings.ReplaceAll(task.ShortID, "-", "_")
	_, err = pool.Exec(ctx, `
		UPDATE tasks SET assignee_session=$2 WHERE id=$1`, task.ID, assignee)
	require.NoError(t, err)
	seedLivenessSession(t, pool, ws, assignee, "", 1, false)

	// The PRODUCTION nudger composition (scope resolver + V1 sender +
	// the hub's send-mark), wrapped only to count: the ordinal question
	// the wedge verdict answers needs the mark the real sender records.
	prodNudger := newBoardNudger(boardScopeFor(pool), &recordingV1Sender{}, hub, nil)
	var nudges atomicInt
	recon := board.NewReconciler(pool, cfg,
		board.WithLivenessSource(hub),
		board.WithNudgeSender(func(ctx context.Context, sessionID string, p board.NudgePayload) error {
			nudges.add(1)
			return prodNudger(ctx, sessionID, p)
		}),
	)

	// Baseline: the hub has seen the worker's tool-call START (the
	// frame that flips derived busy also stamps the index), then the
	// worker goes SILENT inside the command (the sleep). Mid-turn from
	// the first window on.
	hub.ObserveFrame(ws, &abiv1.Event{
		Type:              abiv1.EventType_EVENT_TYPE_PART_START,
		InternalSessionId: assignee,
	})
	midTurn.set(true)

	// Three full lease windows of frame-silence while MID-TURN — the
	// exact shape that killed three workers pre-fix. Every window
	// renews, and the nudger is NEVER called: a mid-turn worker is
	// alive, not quiet.
	for round := 0; round < 3; round++ {
		_, err = pool.Exec(ctx,
			`UPDATE tasks SET lease_expires_at = now() - interval '1 millisecond' WHERE id=$1`, task.ID)
		require.NoError(t, err)
		_, err = recon.Sweep(ctx)
		require.NoError(t, err)

		var stage string
		var token *string
		require.NoError(t, pool.QueryRow(ctx,
			`SELECT stage, claim_token::text FROM tasks WHERE id=$1`, task.ID).Scan(&stage, &token))
		assert.Equal(t, board.StageInProgress, stage,
			"round %d: the sleep-polling worker is mid-tool-call — alive, renewed, never wedged", round)
		require.NotNil(t, token)
	}
	assert.Zero(t, nudges.get(), "a mid-turn worker is never even nudged")

	// The turn ends (the sleep completes; the tool timebox holds) and
	// the worker is quiet-not-busy: the nudge episode OPENS now.
	midTurn.set(false)
	_, err = pool.Exec(ctx,
		`UPDATE tasks SET lease_expires_at = now() - interval '1 millisecond' WHERE id=$1`, task.ID)
	require.NoError(t, err)
	_, err = recon.Sweep(ctx)
	require.NoError(t, err)
	assert.Equal(t, 1, nudges.get(), "post-turn quiet opens the nudge episode")

	// A full window of true silence on the positioned sentinel: the
	// verdict lands — the busy-gate DEFERRED it through the mid-turn
	// windows; it never canceled it.
	_, err = pool.Exec(ctx,
		`UPDATE tasks SET lease_expires_at = now() - interval '1 millisecond' WHERE id=$1`, task.ID)
	require.NoError(t, err)
	_, err = recon.Sweep(ctx)
	require.NoError(t, err)

	var stage string
	require.NoError(t, pool.QueryRow(ctx, `SELECT stage FROM tasks WHERE id=$1`, task.ID).Scan(&stage))
	assert.Equal(t, board.StageFailed, stage, "post-turn silence: the wedge verdict the busy-gate deferred, not canceled")
}

// atomicBool / atomicInt are the sweep-loop's tiny synchronizers (the
// busy closure is read from the reconciler's goroutine).
type atomicBool struct {
	mu sync.Mutex
	v  bool
}

func (a *atomicBool) set(v bool) {
	a.mu.Lock()
	a.v = v
	a.mu.Unlock()
}

func (a *atomicBool) get() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.v
}

type atomicInt struct {
	mu sync.Mutex
	v  int
}

func (a *atomicInt) add(n int) {
	a.mu.Lock()
	a.v += n
	a.mu.Unlock()
}

func (a *atomicInt) get() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.v
}

// TestIntegrationLeaseLiveness_ProductionWiring_ToolStartFrameRenews — the
// DECISIVE wiring pin (the acceptance criterion): a real board engine +
// the production hub over a real schema, where a claimed row whose lease
// has EXPIRED stays in_progress because the usagestream observer stamped
// a TOOL-PART START frame — the live incident's exact shape (a worker
// mid-command longer than the lease window does not lapse).
func TestIntegrationLeaseLiveness_ProductionWiring_ToolStartFrameRenews(t *testing.T) {
	pool := livenessPool(t)
	ctx := context.Background()
	_, err := pool.Exec(ctx, `
		TRUNCATE TABLE board_events, board_transitions, board_dependencies, board_sweeps, tasks, epics, projects
		CASCADE
	`)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `
		INSERT INTO users (id, username, email, password_hash, active, role)
		VALUES ('lease-liveness-user', 'lease-liveness-user', 'll@example.com', 'hash', true, 'user')
		ON CONFLICT (id) DO NOTHING
	`)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `
		INSERT INTO board_config_defaults (user_id, key, value)
		VALUES ('lease-liveness-user', 'stagePersonas', '{}'::jsonb)
		ON CONFLICT (user_id, key) DO NOTHING
	`)
	require.NoError(t, err)

	hub := newBoardLivenessHub(pool)
	cfg := board.EngineConfig{
		AttemptsCap:     3,
		LeaseDuration:   200 * time.Millisecond,
		ThrottleBackoff: time.Hour,
		FailureBackoff:  500 * time.Millisecond,
		DRRQuantum:      1,
		SweepInterval:   time.Second,
	}
	svc := board.NewService(pool, cfg,
		board.WithLivenessSource(hub),
		board.WithNudgeSender(func(context.Context, string, board.NudgePayload) error {
			return nil // never expected: a moving worker is never nudged
		}),
	)
	owner := board.Actor{Kind: board.ActorUser, UserID: "lease-liveness-user", Surface: board.SurfaceREST}

	ws := uuid.New().String()
	_, err = pool.Exec(ctx, `
		INSERT INTO workspaces (id, user_id, name, namespace, created_at, updated_at)
		VALUES ($1::uuid, 'lease-liveness-user', $2, 'default', now(), now())`, ws, "ws-"+ws[:8])
	require.NoError(t, err)
	p, err := svc.CreateProject(ctx, owner, board.ProjectInput{
		Name: "proj-lease-liveness", TargetWorkspaceID: ws, WorkerSlots: 2, Tags: []string{},
	}, "")
	require.NoError(t, err)
	e, err := svc.CreateEpic(ctx, owner, p.ID, "", board.EpicInput{Title: "ep", Outcome: "ship"}, "")
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `UPDATE epics SET status='active' WHERE id=$1`, e.ID)
	require.NoError(t, err)
	task, err := svc.CreateTask(ctx, owner, e.ID, "", board.TaskInput{
		Title: "mid-command", Description: "charter", Tags: []string{},
		AcceptanceCriteria: []board.AcceptanceCriterion{{Text: "c1"}},
	}, "")
	require.NoError(t, err)

	c, err := svc.ClaimNext(ctx, "worker-lease", ws)
	require.NoError(t, err)
	require.Equal(t, task.ID, c.TaskID)
	assignee := "ses_midcmd_" + strings.ReplaceAll(task.ShortID, "-", "_")
	_, err = pool.Exec(ctx, `
		UPDATE tasks SET assignee_session=$2 WHERE id=$1`, task.ID, assignee)
	require.NoError(t, err)
	seedLivenessSession(t, pool, ws, assignee, "", 1, false)

	var frameNudges atomicInt
	recon := board.NewReconciler(pool, cfg,
		board.WithLivenessSource(hub),
		board.WithNudgeSender(func(context.Context, string, board.NudgePayload) error {
			frameNudges.add(1) // #2100-R2: the claim's FIRST expiry sweep challenges it
			return nil
		}),
	)

	// The mid-command shape, three lease windows long: each window the
	// worker's tool produces SOMETHING (a part start, a delta), and
	// each expiry the sweep must renew on that evidence.
	//
	// #2100-R2 re-pin: the FIRST sweep is this ref's first observation,
	// which now baselines every leg at its current stamp — a frame this
	// process saw before the claim existed is not this episode's
	// movement — so round 0 pays a challenge (a nudge: answered or not,
	// never a lapse) and rounds 1-2 renew on the deltas the CLAIM
	// produced. The pin's promise is unchanged: a mid-command worker
	// never lapses and is never wedged.
	for round := 0; round < 3; round++ {
		_, err = pool.Exec(ctx,
			`UPDATE tasks SET lease_expires_at = now() - interval '1 millisecond' WHERE id=$1`, task.ID)
		require.NoError(t, err)
		// #2130 fixture correction: the production tool-call frame
		// carries the typed TOOL part (session.next.tool.called →
		// PART_START with Part.Type=TOOL) — the reaction-class stamp
		// the ladder now reads while a sentinel is live.
		hub.ObserveFrame(ws, &abiv1.Event{
			Type:              abiv1.EventType_EVENT_TYPE_PART_START,
			InternalSessionId: assignee,
			SessionId:         "midcmd-teapot-verifies",
			Part: &abiv1.Part{Type: abiv1.PartType_PART_TYPE_TOOL,
				Payload: &abiv1.Part_Tool{Tool: &abiv1.ToolPart{CallId: "call-" + strconv.Itoa(round), Name: "bash"}}},
		})
		_, err = recon.Sweep(ctx)
		require.NoError(t, err)

		var stage string
		var token *string
		require.NoError(t, pool.QueryRow(ctx,
			`SELECT stage, claim_token::text FROM tasks WHERE id=$1`, task.ID).Scan(&stage, &token))
		assert.Equal(t, board.StageInProgress, stage, "round %d: the mid-command worker does not lapse", round)
		require.NotNil(t, token)
		var nudgeID string
		require.NoError(t, pool.QueryRow(ctx, `SELECT coalesce(nudge_id,'') FROM tasks WHERE id=$1`, task.ID).Scan(&nudgeID))
		if round == 0 {
			assert.Equal(t, 1, frameNudges.get(), "round 0: the first-observed claim is CHALLENGED, not renewed on pre-claim frames")
			assert.NotEmpty(t, nudgeID, "round 0: the sentinel is positioned — a challenge is never a lapse")
		} else {
			assert.Equal(t, 1, frameNudges.get(), "round %d: the claim's own frames RENEW — no further challenge", round)
			assert.Empty(t, nudgeID, "round %d: the renewal cleared the sentinel slot", round)
		}
	}
}

// --- #2040 pins: the movement allowlist (two-class evidence) ------------------
//
// The 2026-11-15 incident: agentd's session-state settle published a
// synthesized SESSION_STATUS event for sessions that had emitted nothing,
// the hub stamped it as movement, and the ladder's renewal arm outran the
// wedge ladder indefinitely — three halted workers held their slots for
// hours on evidence they never produced. The contract fix: only
// worker-activity frames (MESSAGE_*/PART_*) are renewal evidence; every
// other class (session-status settles, reseed publications, lease-state
// transitions, input materializations, error runs — and any unknown future
// type) stamps the OPAQUE index, which carries ZERO renewal authority —
// the engine's quiet arms arm on the first settle-only evidence (round-1
// review).

func TestLeaseLivenessHub_ManagementEventsAreNotWorkerMovement(t *testing.T) {
	hub := newBoardLivenessHub(nil)

	// A synthesized settle — the incident shape.
	hub.ObserveFrame("ws", &abiv1.Event{
		Type:              abiv1.EventType_EVENT_TYPE_SESSION_STATUS,
		Status:            abiv1.SessionStatus_SESSION_STATUS_IDLE,
		InternalSessionId: "ses_settle",
		SessionId:         "settle-phrase",
	})

	hub.mu.Lock()
	_, settleWorkerRaw := hub.framesWorker["ses_settle"]
	_, settleWorkerPhrase := hub.framesWorker["settle-phrase"]
	settleOpaqueRaw := hub.framesOpaque["ses_settle"]
	settleOpaquePhrase := hub.framesOpaque["settle-phrase"]
	hub.mu.Unlock()
	assert.False(t, settleWorkerRaw, "a management settle must not stamp the worker index (raw key)")
	assert.False(t, settleWorkerPhrase, "a management settle must not stamp the worker index (phrase key)")
	assert.Positive(t, settleOpaqueRaw, "the opaque index holds the settle (zero renewal authority — telemetry)")
	assert.Positive(t, settleOpaquePhrase, "the opaque index holds the settle (both identity keys)")

	// Error runs and input materializations are opaque, never worker evidence.
	hub.ObserveFrame("ws", &abiv1.Event{Type: abiv1.EventType_EVENT_TYPE_ERROR, InternalSessionId: "ses_settle"})
	hub.ObserveFrame("ws", &abiv1.Event{Type: abiv1.EventType_EVENT_TYPE_INPUT_RESOLVED, InternalSessionId: "ses_settle"})
	hub.mu.Lock()
	_, errWorker := hub.framesWorker["ses_settle"]
	hub.mu.Unlock()
	assert.False(t, errWorker, "error runs are evidence-neutral for movement")

	// Unknown future types are opaque (never invisible, never worker
	// evidence — their only cost is one wrongful nudge a healthy worker answers).
	hub.ObserveFrame("ws", &abiv1.Event{Type: abiv1.EventType_EVENT_TYPE_SESSION_UPDATED, InternalSessionId: "ses_settle"})
	hub.mu.Lock()
	unknownOpaque := hub.framesOpaque["ses_settle"]
	_, unknownWorker := hub.framesWorker["ses_settle"]
	hub.mu.Unlock()
	assert.Positive(t, unknownOpaque)
	assert.False(t, unknownWorker)

	// #2061/#2064 story 1: the board turn-end event is due-marking
	// signal for the board consumer, NEVER movement evidence — zero
	// liveness/renewal authority by construction. A mutation that names
	// it in the #2040 allowlist (workerActivityStampsEvidence) reddens
	// here: an emitted turn-end (even advanced=true) must not renew a
	// wedged-worker verdict.
	hub.ObserveFrame("ws", &abiv1.Event{
		Type:              abiv1.EventType_EVENT_TYPE_BOARD_TURN_END,
		InternalSessionId: "ses_settle",
		SessionId:         "settle-phrase",
		BoardTurnEnd:      &abiv1.BoardTurnEnd{Advanced: true, Epoch: 1, TurnDurationMs: 42},
	})
	hub.mu.Lock()
	_, turnEndWorker := hub.framesWorker["ses_settle"]
	_, turnEndWorkerPhrase := hub.framesWorker["settle-phrase"]
	turnEndOpaque := hub.framesOpaque["ses_settle"]
	hub.mu.Unlock()
	assert.False(t, turnEndWorker, "BOARD_TURN_END must never stamp the worker index (zero liveness authority)")
	assert.False(t, turnEndWorkerPhrase, "BOARD_TURN_END must never stamp the worker index (either identity key)")
	assert.Greater(t, turnEndOpaque, unknownOpaque, "the board turn-end stays visible as telemetry (a NEWer opaque stamp)")

	// Worker activity stamps the worker index under both identity keys.
	hub.ObserveFrame("ws", &abiv1.Event{
		Type:              abiv1.EventType_EVENT_TYPE_PART_DELTA,
		InternalSessionId: "ses_settle",
		SessionId:         "settle-phrase",
	})
	hub.mu.Lock()
	workerRaw := hub.framesWorker["ses_settle"]
	workerPhrase := hub.framesWorker["settle-phrase"]
	hub.mu.Unlock()
	assert.Positive(t, workerRaw, "PART_DELTA is worker movement evidence")
	assert.Positive(t, workerPhrase, "both identity keys stamp")
}

// TestIntegrationLeaseLiveness_ManagementFramesDoNotRenew pins the
// observation-plane half of the incident fix: a synthesized settle is not
// renewal evidence, but worker activity still is.
func TestIntegrationLeaseLiveness_ManagementFramesDoNotRenew(t *testing.T) {
	pool := livenessPool(t)
	_, err := pool.Exec(context.Background(), `DELETE FROM session_index WHERE workspace_id = 'ws-lease-allowlist'`)
	require.NoError(t, err)

	hub := newBoardLivenessHub(pool)
	seedLivenessSession(t, pool, "ws-lease-allowlist", "ses_quiet2", "quiet2-teapot-verifies", 2, false)
	// Baseline the cursor.
	_ = hub.ObserveAssignees(context.Background(), board.SessionObservations{Refs: []board.AssigneeRef{{SessionID: "ses_quiet2"}}})

	// The incident shape: a settle for a session that emitted nothing.
	hub.ObserveFrame("ws-lease-allowlist", &abiv1.Event{
		Type:              abiv1.EventType_EVENT_TYPE_SESSION_STATUS,
		Status:            abiv1.SessionStatus_SESSION_STATUS_IDLE,
		InternalSessionId: "ses_quiet2",
	})
	res := hub.ObserveAssignees(context.Background(), board.SessionObservations{Refs: []board.AssigneeRef{{SessionID: "ses_quiet2"}}})
	assert.False(t, res["ses_quiet2"].MovedSinceLastSweep, "a synthesized settle is NOT renewal evidence (the incident's poisoning leg)")
	assert.True(t, res["ses_quiet2"].MovedOpaque, "the settle stamps the opaque class (zero renewal authority — quiet arms arm on it)")

	// Worker activity still renews.
	hub.ObserveFrame("ws-lease-allowlist", &abiv1.Event{
		Type:              abiv1.EventType_EVENT_TYPE_PART_END,
		InternalSessionId: "ses_quiet2",
	})
	res = hub.ObserveAssignees(context.Background(), board.SessionObservations{Refs: []board.AssigneeRef{{SessionID: "ses_quiet2"}}})
	assert.True(t, res["ses_quiet2"].MovedSinceLastSweep, "PART_END is renewal evidence")
	assert.False(t, res["ses_quiet2"].MovedOpaque)
}

// TestIntegrationLeaseLiveness_OrdinalLegIsWorkerActivityOnly pins the
// ordinal wedge question: post-sentinel REACTION is worker activity
// only. A settle landing after the sentinel must not read as "the
// worker answered" (the second poisoning leg); since #2130 the
// reaction class is narrower still — a TOOL part (the worker acting),
// never the auto-started turn's message-only frames.
func TestIntegrationLeaseLiveness_OrdinalLegIsWorkerActivityOnly(t *testing.T) {
	pool := livenessPool(t)
	_, err := pool.Exec(context.Background(), `DELETE FROM session_index WHERE workspace_id = 'ws-lease-ordinal2'`)
	require.NoError(t, err)

	hub := newBoardLivenessHub(pool)
	seedLivenessSession(t, pool, "ws-lease-ordinal2", "ses_ord", "ord-teapot-verifies", 2, false)
	_ = hub.ObserveAssignees(context.Background(), board.SessionObservations{Refs: []board.AssigneeRef{{SessionID: "ses_ord"}}})
	hub.markNudge("nudge-allowlist-1", "ses_ord")

	// A settle lands after the sentinel.
	hub.ObserveFrame("ws-lease-ordinal2", &abiv1.Event{
		Type:              abiv1.EventType_EVENT_TYPE_SESSION_STATUS,
		Status:            abiv1.SessionStatus_SESSION_STATUS_IDLE,
		InternalSessionId: "ses_ord",
	})
	res := hub.ObserveAssignees(context.Background(), board.SessionObservations{Refs: []board.AssigneeRef{
		{SessionID: "ses_ord", NudgeID: "nudge-allowlist-1"},
	}})
	assert.False(t, res["ses_ord"].EventsAfterNudge, "a post-sentinel settle is not a reaction")

	// A worker TOOL part lands after the sentinel.
	hub.ObserveFrame("ws-lease-ordinal2", &abiv1.Event{
		Type:              abiv1.EventType_EVENT_TYPE_PART_START,
		InternalSessionId: "ses_ord",
		Part: &abiv1.Part{Type: abiv1.PartType_PART_TYPE_TOOL,
			Payload: &abiv1.Part_Tool{Tool: &abiv1.ToolPart{CallId: "c1", Name: "board_move_stage"}}},
	})
	res = hub.ObserveAssignees(context.Background(), board.SessionObservations{Refs: []board.AssigneeRef{
		{SessionID: "ses_ord", NudgeID: "nudge-allowlist-1"},
	}})
	assert.True(t, res["ses_ord"].EventsAfterNudge, "post-sentinel TOOL activity is the reaction")
}

// TestPinLeaseLiveness_FirstObservationBaselinesEveryLeg — #2100 R2's
// born-red pin (the parked-probe signature, red against v0.44.19): a
// ref this hub has NEVER observed, for a session this process already
// holds frame stamps and a message_count for (the claim's own spawn
// turn, a replica handoff, a restart that pruned the cursor map), is
// the claim's FIRST expiry sweep. Pre-fix the frame legs baselined at
// ZERO there, so those pre-claim stamps read as MovedSinceLastSweep and
// bought a gratuitous renewal: the probe's park+45m nudge window was
// eaten (last_progress_at 22:44:02; renewal 23:29:33 with zero evidence
// behind it) and the nudge only landed at park+90.87m — the original
// #2100 signature. The fix baselines EVERY leg at its current stamp on
// first observation (the dbCount leg already did), so the quiet arms
// own the row and the claim's own activity asserts itself one sweep
// later.
func TestPinLeaseLiveness_FirstObservationBaselinesEveryLeg(t *testing.T) {
	pool := livenessPool(t)
	ctx := context.Background()
	const ws = "ws-lease-firstobs-baseline"
	_, err := pool.Exec(ctx, `DELETE FROM session_index WHERE workspace_id = $1`, ws)
	require.NoError(t, err)

	hub := newBoardLivenessHub(pool)
	seedLivenessSession(t, pool, ws, "ses_parked", "parked-teapot-verifies", 3, false)
	// The pre-claim evidence this process holds: the claim's spawn turn
	// emitted worker frames, and a settle landed after it (opaque leg).
	hub.ObserveFrame(ws, &abiv1.Event{
		Type:              abiv1.EventType_EVENT_TYPE_PART_START,
		InternalSessionId: "ses_parked",
	})
	hub.ObserveFrame(ws, &abiv1.Event{
		Type:              abiv1.EventType_EVENT_TYPE_SESSION_STATUS,
		Status:            abiv1.SessionStatus_SESSION_STATUS_IDLE,
		InternalSessionId: "ses_parked",
	})
	require.Positive(t, hub.framesWorker["ses_parked"], "the fixture: a worker stamp exists pre-observation")
	require.Positive(t, hub.framesOpaque["ses_parked"], "the fixture: an opaque stamp exists pre-observation")

	// FIRST observation of the ref — the claim's first expiry sweep.
	res := hub.ObserveAssignees(ctx, board.SessionObservations{Refs: []board.AssigneeRef{{SessionID: "ses_parked"}}})
	obs := res["ses_parked"]
	require.True(t, obs.Observed && obs.Exists, "the row is observed (the evidence plane is answering)")
	assert.False(t, obs.MovedSinceLastSweep,
		"BORN-RED: pre-claim frames are not this episode's movement — first observation baselines EVERY leg, so a parked claim reaches its first expiry un-renewed (nudged, not renewed)")
	assert.False(t, obs.MovedOpaque, "the opaque leg baselines too (zero renewal authority either way, but never a phantom delta)")

	// The contrast arms (the fix must not blind the ladder): the claim's
	// OWN activity asserts itself from the next sweep on, per leg.
	hub.ObserveFrame(ws, &abiv1.Event{
		Type:              abiv1.EventType_EVENT_TYPE_PART_DELTA,
		InternalSessionId: "ses_parked",
	})
	res = hub.ObserveAssignees(ctx, board.SessionObservations{Refs: []board.AssigneeRef{{SessionID: "ses_parked"}}})
	assert.True(t, res["ses_parked"].MovedSinceLastSweep, "a frame after the baseline is renewal evidence (the busy worker is never blinded)")

	seedLivenessSession(t, pool, ws, "ses_parked", "parked-teapot-verifies", 4, false)
	res = hub.ObserveAssignees(ctx, board.SessionObservations{Refs: []board.AssigneeRef{{SessionID: "ses_parked"}}})
	assert.True(t, res["ses_parked"].MovedSinceLastSweep, "the DB leg's delta still renews (the leg that already baselined correctly)")

	hub.ObserveFrame(ws, &abiv1.Event{
		Type:              abiv1.EventType_EVENT_TYPE_SESSION_STATUS,
		Status:            abiv1.SessionStatus_SESSION_STATUS_IDLE,
		InternalSessionId: "ses_parked",
	})
	res = hub.ObserveAssignees(ctx, board.SessionObservations{Refs: []board.AssigneeRef{{SessionID: "ses_parked"}}})
	assert.False(t, res["ses_parked"].MovedSinceLastSweep, "a settle after the baseline is still not renewal evidence")
	assert.True(t, res["ses_parked"].MovedOpaque, "the opaque leg measures from the baselined stamp")
}

// laneSeed seeds one claimable lane (workspace→project→epic→task)
// through the real engine service and claims it, returning the claim,
// the task id and the assignee ref the hub will be asked about.
func laneSeed(t *testing.T, pool *pgxpool.Pool, svc *board.Service, tag string) (ws, taskID, assignee, token string) {
	t.Helper()
	userID := "lease-" + tag + "-user"
	owner := board.Actor{Kind: board.ActorUser, UserID: userID, Surface: board.SurfaceREST}
	ctx := context.Background()
	_, err := pool.Exec(ctx, `
		TRUNCATE TABLE board_events, board_transitions, board_dependencies, board_sweeps, tasks, epics, projects
		CASCADE`)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `
		INSERT INTO users (id, username, email, password_hash, active, role)
		VALUES ($1, $1, $2, 'hash', true, 'user')
		ON CONFLICT (id) DO NOTHING`, userID, tag+"@example.com")
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `
		INSERT INTO board_config_defaults (user_id, key, value)
		VALUES ($1, 'stagePersonas', '{}'::jsonb)
		ON CONFLICT (user_id, key) DO NOTHING`, userID)
	require.NoError(t, err)

	ws = uuid.New().String()
	_, err = pool.Exec(ctx, `
		INSERT INTO workspaces (id, user_id, name, namespace, created_at, updated_at)
		VALUES ($1::uuid, $2, $3, 'default', now(), now())`, ws, userID, "ws-"+ws[:8])
	require.NoError(t, err)
	p, err := svc.CreateProject(ctx, owner, board.ProjectInput{
		Name: "proj-" + tag, TargetWorkspaceID: ws, WorkerSlots: 2, Tags: []string{},
	}, "")
	require.NoError(t, err)
	e, err := svc.CreateEpic(ctx, owner, p.ID, "", board.EpicInput{Title: "ep", Outcome: "ship"}, "")
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `UPDATE epics SET status='active' WHERE id=$1`, e.ID)
	require.NoError(t, err)
	task, err := svc.CreateTask(ctx, owner, e.ID, "", board.TaskInput{
		Title: tag, Description: "charter", Tags: []string{},
		AcceptanceCriteria: []board.AcceptanceCriterion{{Text: "c1"}},
	}, "")
	require.NoError(t, err)

	c, err := svc.ClaimNext(ctx, "worker-"+tag, ws)
	require.NoError(t, err)
	require.Equal(t, task.ID, c.TaskID)
	assignee = "ses_" + strings.ReplaceAll(tag, "-", "_")
	_, err = pool.Exec(ctx, `UPDATE tasks SET assignee_session=$2 WHERE id=$1`, task.ID, assignee)
	require.NoError(t, err)
	token = c.ClaimToken
	return ws, task.ID, assignee, token
}

// TestPinLeaseLiveness_ProductionWiring_ParkedClaimIsNudgedAtFirstExpiry
// — the lane's END-TO-END born-red pin (v0.44.19's probe signature,
// through the production composition: the real hub + the real
// reconciler + the real nudger over a real schema).
//
// The worker claims, does its spawn-turn work (the hub sees that
// frame), and PARKS. At the claim's FIRST expiry sweep the hub is
// asked about this ref for the first time — pre-fix the frame legs
// baselined at ZERO there, so the spawn turn's own stamp read as
// movement and the ladder renewed the parked claim with zero evidence
// behind it, forever (probe row 615a8cf1: last_progress_at 22:44:02,
// silent renewal 23:29:33, first nudge only at park+90.87m). Post-fix
// the parked claim is NUDGED at its first expiry and the wedge verdict
// lands at the measure window's close — and the trail shows zero
// renewals for the row.
func TestPinLeaseLiveness_ProductionWiring_ParkedClaimIsNudgedAtFirstExpiry(t *testing.T) {
	pool := livenessPool(t)
	ctx := context.Background()
	hub := newBoardLivenessHub(pool)

	cfg := board.EngineConfig{
		AttemptsCap:        3,
		LeaseDuration:      45 * time.Minute, // the prod window (the clock seam rewinds the expiry instead)
		NudgeMeasureWindow: 200 * time.Millisecond,
		ThrottleBackoff:    time.Hour,
		FailureBackoff:     500 * time.Millisecond,
		DRRQuantum:         1,
		SweepInterval:      time.Second,
	}
	svc := board.NewService(pool, cfg, board.WithLivenessSource(hub))

	ws, taskID, assignee, token := laneSeed(t, pool, svc, "parked-claim")
	seedLivenessSession(t, pool, ws, assignee, "", 3, false)

	// The parking turn's own activity — the ONLY evidence the hub
	// holds when the claim's first expiry sweep asks about it.
	hub.ObserveFrame(ws, &abiv1.Event{
		Type:              abiv1.EventType_EVENT_TYPE_PART_START,
		InternalSessionId: assignee,
	})
	require.Positive(t, hub.framesWorker[assignee], "the fixture: the spawn turn stamped a worker frame pre-observation")

	// The PRODUCTION nudger composition (scope resolver + V1 sender +
	// the hub's send-mark), wrapped only to count.
	prodNudger := newBoardNudger(boardScopeFor(pool), &recordingV1Sender{}, hub, nil)
	var nudges atomicInt
	recon := board.NewReconciler(pool, cfg,
		board.WithLivenessSource(hub),
		board.WithNudgeSender(func(ctx context.Context, sessionID string, p board.NudgePayload) error {
			nudges.add(1)
			return prodNudger(ctx, sessionID, p)
		}),
	)

	expire := func() {
		_, err := pool.Exec(ctx,
			`UPDATE tasks SET lease_expires_at = now() - interval '1 millisecond' WHERE id=$1`, taskID)
		require.NoError(t, err)
	}

	// Sweep 1 — the claim's FIRST expiry sweep.
	expire()
	_, err := recon.Sweep(ctx)
	require.NoError(t, err)

	assert.Equal(t, 1, nudges.get(),
		"BORN-RED: the parked claim is NUDGED at its first expiry (pre-fix the zero-baselined frame legs read the spawn turn as movement and bought a silent renewal — the nudge window was eaten, park+45m → park+90.87m)")
	var stage string
	var nudgeID string
	require.NoError(t, pool.QueryRow(ctx,
		`SELECT stage, coalesce(nudge_id,'') FROM tasks WHERE id=$1`, taskID).Scan(&stage, &nudgeID))
	assert.Equal(t, board.StageInProgress, stage, "the claim is challenged, not renewed-away and not lapsed")
	assert.NotEmpty(t, nudgeID, "the sentinel is positioned (the wedge verdict measures against it next sweep)")
	require.NotEmpty(t, token)

	var renewEvents int
	require.NoError(t, pool.QueryRow(ctx,
		`SELECT count(*) FROM board_events WHERE action='renew' AND item_id=$1`, taskID).Scan(&renewEvents))
	assert.Zero(t, renewEvents, "no gratuitous renewal reached the trail (and post-#2100-R4 a real one would)")

	// Sweep 2 — the measure window closes with the claim still silent:
	// the ladder PROCEEDS to the verdict. Pre-fix this sweep never
	// happened on schedule: the renewal deferred it by a full lease
	// window, and the next one deferred it again — the 2.5-day zombie.
	time.Sleep(300 * time.Millisecond)
	expire()
	_, err = recon.Sweep(ctx)
	require.NoError(t, err)
	require.NoError(t, pool.QueryRow(ctx, `SELECT stage FROM tasks WHERE id=$1`, taskID).Scan(&stage))
	assert.Equal(t, board.StageFailed, stage,
		"the parked claim dies on schedule (park → nudge → verdict): the ladder's own cadence, not a renewal orbit")
}
