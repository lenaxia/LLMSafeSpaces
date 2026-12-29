// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package app

import (
	"context"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/pkg/board"
)

// board_presence_watchdog_test.go — design 0073 lane 1's watchdog pins
// (the PG half; testharness skips without a DB). Pins, per the story's
// first acceptance criterion:
//
//   - CHANNEL-DOWN: the freeze is a renew-in-place (never a kill — the
//     stage and claim survive), audited + counted (never silent), and
//     past ChannelDownEscalation 2h the rows escalate origin
//     stale_presence (the owner question — bounded, never forever).
//   - THE CEILING: a fresh authority-class mid_turn row past
//     MidTurnCeiling 4h escalates origin stuck_turn; a pi
//     diagnostic-class row never drives it (the §3.4/§3.5 filter).
//   - Feature-off: no channel row = nothing (never-on, not down).

const (
	// workspaces.id is a uuid column — the seed id must be uuid-shaped
	// (the pins' first real execution caught the string form: SQLSTATE
	// 22P02 at the FK chain's head).
	presenceWatchWorkspace  = "77777777-8888-9999-aaaa-bbbbbbbbbbbb"
	presenceWatchProject    = "11111111-2222-3333-4444-555555555501"
	presenceWatchEpic       = "11111111-2222-3333-4444-555555555502"
	presenceWatchTask       = "11111111-2222-3333-4444-555555555503"
	presenceWatchTaskPi     = "11111111-2222-3333-4444-555555555504"
	presenceWatchAssignee   = "framed-teapot-verifies" // the phrase form (the engine's storage shape)
	presenceWatchRaw        = "ses_0073_worker"
	presenceWatchAssigneePi = "quiet-lagoon-wanders" // the pi leg's own phrase (the filter must bind the row to the task to mean anything)
	presenceWatchRawPi      = "ses_0073_pi"
)

func newTestWatchdog(pool *pgxpool.Pool, lease time.Duration) *boardPresenceWatchdog {
	w := newBoardPresenceWatchdog(pool, lease)
	w.cfg.logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	return w
}

func seedPresenceWatchdogBoard(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	ctx := context.Background()
	_, err := pool.Exec(ctx, `
		INSERT INTO users (id, username, email, password_hash, active, role)
		VALUES ('u-0073', 'u-0073', 'u0073@example.test', 'h', true, 'user')
		ON CONFLICT (id) DO NOTHING;
		INSERT INTO workspaces (id, user_id, name, namespace)
		VALUES ('`+presenceWatchWorkspace+`', 'u-0073', 'ws-0073', 'ns-0073')
		ON CONFLICT (id) DO NOTHING;
		INSERT INTO projects (id, short_id, user_id, name, target_workspace_id)
		VALUES ('`+presenceWatchProject+`', 'prj-0073wd01', 'u-0073', 'p-0073', '`+presenceWatchWorkspace+`')
		ON CONFLICT (id) DO NOTHING;
		INSERT INTO epics (id, short_id, project_id, title, project_name, status)
		VALUES ('`+presenceWatchEpic+`', 'epc-0073wd02', '`+presenceWatchProject+`', 'E', 'p-0073', 'active')
		ON CONFLICT (id) DO NOTHING`)
	require.NoError(t, err, "seed board FK chain")
}

// seedPresenceClaimedTask plants (or RESETS — the upsert re-arms lease,
// token, and flag state) one in-flight claim: the pins are plain go
// tests sharing the workspace rows with no suite TRUNCATE, so each
// pin's seed must leave the row exactly as THIS pin declares it, no
// matter what an earlier pin escalated it to. short_id is a parameter:
// two tasks under one project need distinct short ids
// (tasks_uq_project_short).
func seedPresenceClaimedTask(t *testing.T, pool *pgxpool.Pool, id, shortID, assignee string, leaseExp time.Time) {
	t.Helper()
	_, err := pool.Exec(context.Background(), `
		INSERT INTO tasks (id, short_id, project_id, epic_id, title, project_name, epic_name,
		                   stage, assignee_session, claim_token, lease_expires_at, pending_input)
		VALUES ($1, $2, $3, $4, 'presence watchdog pin', 'p-0073', 'E',
		        'in_progress', $5, gen_random_uuid(), $6, false)
		ON CONFLICT (id) DO UPDATE SET
		  stage='in_progress', assignee_session=EXCLUDED.assignee_session,
		  claim_token=gen_random_uuid(), lease_expires_at=EXCLUDED.lease_expires_at,
		  pending_input=false, pending_origin=NULL, wait_on=NULL, wait_reason=NULL`,
		id, shortID, presenceWatchProject, presenceWatchEpic, assignee, leaseExp)
	require.NoError(t, err)
}

// resetPresenceWatchdogState clears the cross-test residue the pins
// share: an earlier pin's channel beat (a stale row would read as
// channel-down here) and its presence rows. The task rows are handled
// by each pin's own seed upsert.
func resetPresenceWatchdogState(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	ctx := context.Background()
	// One statement per Exec: parameters force pgx's extended protocol,
	// which refuses multiple commands in one prepared statement (42601 —
	// the pins' fourth catch).
	_, err := pool.Exec(ctx, `DELETE FROM presence_channels WHERE workspace_id=$1`, presenceWatchWorkspace)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `DELETE FROM session_presence WHERE workspace_id=$1`, presenceWatchWorkspace)
	require.NoError(t, err)
}

func presenceChannelBeatAge(t *testing.T, pool *pgxpool.Pool, age time.Duration) {
	t.Helper()
	_, err := pool.Exec(context.Background(), `
		INSERT INTO presence_channels (workspace_id, last_beat_at, agentd_instance, sessions_published)
		VALUES ($1, now() - $2::interval, 'agentd-0073-test', 1)
		ON CONFLICT (workspace_id) DO UPDATE SET last_beat_at = EXCLUDED.last_beat_at`,
		presenceWatchWorkspace, age.String())
	require.NoError(t, err)
}

func presenceRow(t *testing.T, pool *pgxpool.Pool, rawID, state string, turnStartAgo, publishedAgo time.Duration, harness string) {
	t.Helper()
	_, err := pool.Exec(context.Background(), `
		INSERT INTO session_presence (session_id, workspace_id, state, state_since, turn_started_at, last_frame_at,
		                              reaction_seq, turn_seq, ask_episodes, harness, agentd_instance, published_at)
		VALUES ($1, $2, $3, now() - $4::interval, now() - $4::interval, now() - $4::interval,
		        0, 0, 0, $5, 'agentd-0073-test', now() - $6::interval)
		ON CONFLICT (session_id) DO UPDATE SET state = EXCLUDED.state,
		  turn_started_at = EXCLUDED.turn_started_at, published_at = EXCLUDED.published_at, harness = EXCLUDED.harness`,
		rawID, presenceWatchWorkspace, state, turnStartAgo.String(), harness, publishedAgo.String())
	require.NoError(t, err)
}

func taskStageAndPark(t *testing.T, pool *pgxpool.Pool, id string) (stage string, pending bool, origin *string, claim *string) {
	t.Helper()
	err := pool.QueryRow(context.Background(),
		`SELECT stage, pending_input, pending_origin, claim_token::text FROM tasks WHERE id=$1`, id).
		Scan(&stage, &pending, &origin, &claim)
	require.NoError(t, err)
	return
}

// TestPin_0073_ChannelDown_FreezesThenEscalates_NeverKillNeverSilent —
// §8.1's whole arc in one pin: a stale channel (2m — the down signal)
// FREEZES the workspace's expiring claims (renew-in-place, audited —
// never a silent renewal, never a wedge); at 2h past the last beat the
// bound escalates origin stale_presence (the owner question). The
// stage NEVER moves and the claim NEVER drops (never a kill).
func TestPin_0073_ChannelDown_FreezesThenEscalates_NeverKillNeverSilent(t *testing.T) {
	pool := livenessPool(t)
	ctx := context.Background()
	seedPresenceWatchdogBoard(t, pool)
	resetPresenceWatchdogState(t, pool)
	seedPresenceClaimedTask(t, pool, presenceWatchTask, "tsk-0073wd03", presenceWatchAssignee, time.Now().Add(20*time.Second))

	w := newTestWatchdog(pool, 15*time.Minute)

	// #2688: a beating channel with a live claim exports down=0.
	presenceChannelBeatAge(t, pool, 5*time.Second)
	w.pass(ctx)
	require.Equal(t, 0.0, testutil.ToFloat64(boardPresenceDownGauge.WithLabelValues(presenceWatchWorkspace)))
	require.Equal(t, 1.0, testutil.ToFloat64(boardPresenceLiveClaimsGauge.WithLabelValues(presenceWatchWorkspace)))

	// The channel went dark 2 minutes ago (past the 90s staleness
	// bound, far inside the 2h escalation bound).
	presenceChannelBeatAge(t, pool, 2*time.Minute)
	w.pass(ctx)
	// #2688: the presence-gap gauge flips (the alert's input).
	require.Equal(t, 1.0, testutil.ToFloat64(boardPresenceDownGauge.WithLabelValues(presenceWatchWorkspace)),
		"stale channel + live claim = presence gap")
	require.GreaterOrEqual(t, testutil.ToFloat64(boardPresenceBeatAgeGauge.WithLabelValues(presenceWatchWorkspace)), 120.0)

	stage, pending, _, claim := taskStageAndPark(t, pool, presenceWatchTask)
	require.Equal(t, "in_progress", stage, "the freeze is a renew-in-place — never a stage change")
	require.False(t, pending, "the freeze does not park the row (no owner question yet)")
	require.NotNil(t, claim, "the freeze never drops the claim")
	// The freeze RENEWED the nearly-expiring lease (the suspension-freeze shape).
	var leaseExp time.Time
	require.NoError(t, pool.QueryRow(ctx, `SELECT lease_expires_at FROM tasks WHERE id=$1`, presenceWatchTask).Scan(&leaseExp))
	require.Greater(t, time.Until(leaseExp), 10*time.Minute, "the frozen claim was renewed in place (the full lease quantum)")
	// …and it is AUDITED (never silent): the channel_down freeze event.
	var freezes int
	require.NoError(t, pool.QueryRow(ctx,
		`SELECT count(*) FROM board_events WHERE action='presence_freeze' AND item_id=$1`, presenceWatchTask).Scan(&freezes))
	require.Equal(t, 1, freezes, "the freeze mints its audit row naming source=channel_down")
	var payload string
	require.NoError(t, pool.QueryRow(ctx,
		`SELECT payload::text FROM board_events WHERE action='presence_freeze' AND item_id=$1`, presenceWatchTask).Scan(&payload))
	require.Contains(t, payload, "channel_down", "the audit event names its source")

	// Escalation at the bound: age the beat past 2h.
	presenceChannelBeatAge(t, pool, 2*time.Hour+time.Minute)
	w.pass(ctx)

	var origin *string
	stage, pending, origin, claim = taskStageAndPark(t, pool, presenceWatchTask)
	require.Equal(t, "in_progress", stage, "the escalation is a flag write — the row keeps its real stage (never a kill)")
	require.True(t, pending, "the ChannelDownEscalation bound parks the row (the owner question)")
	require.NotNil(t, origin)
	require.Equal(t, "stale_presence", *origin, "the channel-down escalation's origin (the publisher-stopped class)")
	require.NotNil(t, claim, "the escalated row keeps its claim")
	var reason string
	require.NoError(t, pool.QueryRow(ctx, `SELECT wait_reason FROM tasks WHERE id=$1`, presenceWatchTask).Scan(&reason))
	require.Contains(t, reason, "presence channel down", "the wait_reason names the channel-down class for the operator")
	var escalations int
	require.NoError(t, pool.QueryRow(ctx,
		`SELECT count(*) FROM board_events WHERE action='presence_escalation' AND item_id=$1`, presenceWatchTask).Scan(&escalations))
	require.Equal(t, 1, escalations, "the escalation is audited (never silent)")
	require.Equal(t, 1.0, testutil.ToFloat64(boardPresenceDownGauge.WithLabelValues(presenceWatchWorkspace)),
		"#2688: the escalated (pending_input) claim is still live — the signal holds past the owner question")

	// Idempotence: a second pass does not double-write.
	w.pass(ctx)
	require.NoError(t, pool.QueryRow(ctx,
		`SELECT count(*) FROM board_events WHERE action='presence_escalation' AND item_id=$1`, presenceWatchTask).Scan(&escalations))
	require.Equal(t, 1, escalations)
}

// TestPin_0073_Ceiling_StuckTurnOwnerQuestion — a FRESH authority-class
// mid_turn row whose turn window passed MidTurnCeiling escalates origin
// stuck_turn (activity-without-progress is an OWNER question). A
// diagnostic-class pi row NEVER drives it (the §3.4/§3.5 harness
// filter).
func TestPin_0073_Ceiling_StuckTurnOwnerQuestion(t *testing.T) {
	pool := livenessPool(t)
	ctx := context.Background()
	seedPresenceWatchdogBoard(t, pool)
	resetPresenceWatchdogState(t, pool)
	// The phrase↔raw resolution the ceiling join rides.
	seedLivenessSession(t, pool, presenceWatchWorkspace, presenceWatchRaw, presenceWatchAssignee, 3, false)
	seedLivenessSession(t, pool, presenceWatchWorkspace, presenceWatchRawPi, presenceWatchAssigneePi, 3, false)
	seedPresenceClaimedTask(t, pool, presenceWatchTask, "tsk-0073wd03", presenceWatchAssignee, time.Now().Add(30*time.Minute))
	seedPresenceClaimedTask(t, pool, presenceWatchTaskPi, "tsk-0073wd04", presenceWatchAssigneePi, time.Now().Add(30*time.Minute))

	// The opencode worker: mid_turn, FRESH publication (the loop still
	// attests — bounded by the ceiling, not freshness), turn window 5h.
	presenceRow(t, pool, presenceWatchRaw, board.PresenceStateMidTurn, 5*time.Hour, 10*time.Second, "opencode")
	w := newTestWatchdog(pool, 15*time.Minute)
	w.pass(ctx)

	_, pending, origin, _ := taskStageAndPark(t, pool, presenceWatchTask)
	require.True(t, pending, "the 4h ceiling parks the row (the stuck_turn owner question)")
	require.NotNil(t, origin)
	require.Equal(t, "stuck_turn", *origin)
	var reason string
	require.NoError(t, pool.QueryRow(ctx, `SELECT wait_reason FROM tasks WHERE id=$1`, presenceWatchTask).Scan(&reason))
	require.Contains(t, reason, "stuck turn", "the wait_reason names the turn facts")

	// The pi row is diagnostic-class: publishing it for the SAME shape
	// (now as the only mid_turn row) drives NOTHING on the second task.
	presenceRow(t, pool, presenceWatchRaw, board.PresenceStateIdle, time.Minute, 10*time.Second, "opencode")
	presenceRow(t, pool, presenceWatchRawPi, board.PresenceStateMidTurn, 5*time.Hour, 10*time.Second, "pi")
	w.pass(ctx)
	_, pending, origin, _ = taskStageAndPark(t, pool, presenceWatchTaskPi)
	require.False(t, pending, "a pi diagnostic row never drives the ceiling (harness-class filtered)")
	require.Nil(t, origin)
}

// TestPin_0073_NoChannelRow_FeatureOffNeverDown — a workspace with NO
// presence channel row (the publisher flag default OFF) is the
// feature-off shape: the watchdog's arms touch nothing.
func TestPin_0073_NoChannelRow_FeatureOffNeverDown(t *testing.T) {
	pool := livenessPool(t)
	ctx := context.Background()
	seedPresenceWatchdogBoard(t, pool)
	resetPresenceWatchdogState(t, pool)
	seedPresenceClaimedTask(t, pool, presenceWatchTask, "tsk-0073wd03", presenceWatchAssignee, time.Now().Add(20*time.Second))

	w := newTestWatchdog(pool, 15*time.Minute)
	w.pass(ctx)

	var leaseExp time.Time
	require.NoError(t, pool.QueryRow(ctx, `SELECT lease_expires_at FROM tasks WHERE id=$1`, presenceWatchTask).Scan(&leaseExp))
	require.Less(t, time.Until(leaseExp), time.Minute, "no channel row: nothing renews (feature-off, not channel-down)")
	_, pending, origin, _ := taskStageAndPark(t, pool, presenceWatchTask)
	require.False(t, pending)
	require.Nil(t, origin)
}
