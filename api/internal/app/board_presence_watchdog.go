// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package app

// board_presence_watchdog.go — design 0073 §3.3/§8.1 (lease ladder v3,
// lane 1): the presence publisher's health arm, API-side. The publisher
// (agentd) writes the rows; SOMETHING must own the failure directions
// of the channel itself. This watchdog owns the two TIME-driven bounds
// the design pins on my lane:
//
//   - CHANNEL-DOWN (§8.1, the "never silent, never a kill" rule): a
//     workspace whose presence channel row is stale (≥ ~2 missed beats)
//     has its in-flight claims FROZEN — renew-in-place, audited with
//     source=channel_down — no nudges it cannot deliver, no wedges on
//     workers it cannot observe, no silent renewals. Past
//     ChannelDownEscalation (2h from the last beat, one value
//     everywhere — red-team F6) the rows escalate to pending_input
//     origin stale_presence: the owner question. NEVER forever, never
//     silent (alert + audit + counters), never a kill.
//   - TURN CEILING (§3.3): a FRESH authority-class mid_turn row whose
//     turn_started_at is older than MidTurnCeiling (4h) escalates
//     origin stuck_turn — activity-without-progress is an OWNER
//     question, never a silent wedge and never a silent re-pool (the
//     lease-evidence-core Ceiling ruling).
//
// Row-driven by construction: a workspace with NO channel row (the
// publisher flag default ON since §11 lane 4, but the pod predates the
// flip or resolved the kill-switch — never published) is the
// feature-off shape, not channel-down: the watchdog skips it entirely.
// Lane 2's engine consult (board.ladderV3) composes on the same tables
// for the decision-loop arms; this file owns only the
// publisher-health clocks.

import (
	"context"
	"encoding/json"
	"expvar"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/lenaxia/llmsafespaces/pkg/board"
)

// recordBoardWatchdogEvent writes one idempotent audit row (the
// board_events insert's app-side twin — the reconciler's own
// recordEventTx discipline: deterministic ids replay to the same state,
// ON CONFLICT is a no-op). The actor is the system reconciler (the
// watchdog's writes are engine-side, exempt from caller guards by
// construction).
func recordBoardWatchdogEvent(ctx context.Context, tx pgx.Tx, projectID, id, action, itemID string, payload map[string]any) error {
	b, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	actor, _ := json.Marshal(map[string]string{"kind": "system", "surface": "reconciler"})
	_, err = tx.Exec(ctx, `
		INSERT INTO board_events (id, project_id, item_kind, item_id, action, actor, payload)
		VALUES ($1, $2, 'task', $3, $4, $5, $6)
		ON CONFLICT (project_id, id) DO NOTHING`,
		id, projectID, itemID, action, actor, b)
	return err
}

// Presence-watchdog gauges (the "never silent" surface — /debug/vars).
var (
	boardPresenceChannelFreezes   expvar.Int
	boardPresenceChannelEscalates expvar.Int
	boardPresenceCeilingEscalates expvar.Int
)

func init() {
	expvar.Publish("board_presence_channel_freezes_total", &boardPresenceChannelFreezes)
	expvar.Publish("board_presence_channel_escalations_total", &boardPresenceChannelEscalates)
	expvar.Publish("board_presence_ceiling_escalations_total", &boardPresenceCeilingEscalates)
}

// boardPresenceWatchdogConfig carries the lane-1 bounds (all
// test-injectable; production uses the design defaults).
type boardPresenceWatchdogConfig struct {
	pool              *pgxpool.Pool
	lease             time.Duration // the freeze's renewal quantum
	freshness         time.Duration // presence row freshness (effective-state decay)
	channelStaleAfter time.Duration // the channel-down signal
	channelEscalation time.Duration // ChannelDownEscalation (2h)
	ceiling           time.Duration // MidTurnCeiling (4h)
	interval          time.Duration // the tick
	logger            interface {
		Warn(msg string, args ...any)
		Info(msg string, args ...any)
	}
}

// boardPresenceWatchdog is the loop owner.
type boardPresenceWatchdog struct {
	cfg boardPresenceWatchdogConfig
	gap *presenceGapTracker // #2688: the presence-gap metric (observe-only)
	// countLiveClaims is the presence-gap perimeter's read (seamed so
	// the failure shape is testable without a DB); nil ⇒ the pool query.
	countLiveClaims func(ctx context.Context) (map[string]int, error)
}

// newBoardPresenceWatchdog constructs the watchdog with the design
// defaults (§3.3/§8.1: freshness ~5m, channel stale ~90s, escalation
// 2h, ceiling 4h; interval = the sweep rhythm 30s).
func newBoardPresenceWatchdog(pool *pgxpool.Pool, lease time.Duration) *boardPresenceWatchdog {
	return &boardPresenceWatchdog{cfg: boardPresenceWatchdogConfig{
		pool:              pool,
		lease:             lease,
		freshness:         board.PresenceFreshnessDefault,
		channelStaleAfter: board.PresenceChannelStaleAfterDef,
		channelEscalation: board.ChannelDownEscalationDefault,
		ceiling:           board.MidTurnCeilingDefault,
		interval:          30 * time.Second,
	}, gap: newPresenceGapTracker()}
}

// warn/info are the nil-logger belt: the shipped-posture crash (kind
// posture gate, PR #2146 run 1) was a scan error hitting a watchdog
// constructed WITHOUT a logger — the error branch's own Warn call
// segfaulted the API into a crash loop. A watchdog with no logger
// stays silent-but-alive; the scan retries next tick either way.
func (w *boardPresenceWatchdog) warn(msg string, args ...any) {
	if w == nil || w.cfg.logger == nil {
		return
	}
	w.cfg.logger.Warn(msg, args...)
}

func (w *boardPresenceWatchdog) info(msg string, args ...any) {
	if w == nil || w.cfg.logger == nil {
		return
	}
	w.cfg.logger.Info(msg, args...)
}

// setLogger installs the app logger (the production wiring — the
// constructor stays signature-stable for the test fixtures, which
// inject their own).
func (w *boardPresenceWatchdog) setLogger(l interface {
	Warn(msg string, args ...any)
	Info(msg string, args ...any)
}) {
	if w != nil {
		w.cfg.logger = l
	}
}

// Run drives the loop for the app's lifetime. Any replica may run it
// (the writes are guarded/idempotent — the reconciler's own arbitration
// posture: SKIP LOCKED is unnecessary because every write is a keyed
// idempotent UPDATE + a conflict-keyed audit event).
func (w *boardPresenceWatchdog) Run(ctx context.Context) {
	if w == nil || w.cfg.pool == nil {
		return
	}
	tick := time.NewTicker(w.cfg.interval)
	defer tick.Stop()
	for {
		w.pass(ctx)
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

// pass runs both arms; each arm fails OPEN (a transient DB error logs
// and retries next tick — never a silent skip, never a wedge).
func (w *boardPresenceWatchdog) pass(ctx context.Context) {
	w.channelDownArm(ctx)
	w.ceilingArm(ctx)
}

// presenceChannelRow is one channel read.
type presenceChannelRow struct {
	workspaceID string
	lastBeat    time.Time
	instance    *string
}

// channelDownArm freezes (and escalates past the bound) every
// stale-channel workspace's in-flight claims.
func (w *boardPresenceWatchdog) channelDownArm(ctx context.Context) {
	rows, err := w.cfg.pool.Query(ctx, `
		SELECT workspace_id::text, last_beat_at, agentd_instance FROM presence_channels`)
	if err != nil {
		boardPresenceGapObserveFailuresCounter.WithLabelValues(presenceGapStageChannelRead).Inc()
		w.warn("board presence watchdog: channel read failed (arm skipped this tick)",
			"error", err.Error())
		return
	}
	var chans []presenceChannelRow
	for rows.Next() {
		var ch presenceChannelRow
		if err := rows.Scan(&ch.workspaceID, &ch.lastBeat, &ch.instance); err != nil {
			rows.Close()
			boardPresenceGapObserveFailuresCounter.WithLabelValues(presenceGapStageChannelRead).Inc()
			w.warn("board presence watchdog: channel row scan failed", "error", err.Error())
			return
		}
		chans = append(chans, ch)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		boardPresenceGapObserveFailuresCounter.WithLabelValues(presenceGapStageChannelRead).Inc()
		w.warn("board presence watchdog: channel read truncated", "error", err.Error())
		return
	}
	now := time.Now()
	w.observeGap(ctx, chans, now)
	for _, ch := range chans {
		age := now.Sub(ch.lastBeat)
		if age <= w.cfg.channelStaleAfter {
			continue // healthy beat — nothing to own
		}
		beatKey := ch.lastBeat.Unix()
		w.freezeWorkspaceClaims(ctx, ch, age)
		if age > w.cfg.channelEscalation {
			w.escalateWorkspaceClaims(ctx, ch, beatKey, age)
		}
	}
}

// liveClaimsByWorkspaceSQL counts every live claim per workspace — the
// presence-gap metric's perimeter. Deliberately wider than the arm's
// inFlightClaimsSQL: paused and pending_input (escalated) claims are not
// frozen by the arm, but they are still held claims on a workspace whose
// agentd is not publishing, so the signal holds past the 2h escalation
// instead of resolving the moment the owner question is filed.
const liveClaimsByWorkspaceSQL = `
	SELECT p.target_workspace_id::text, count(*) FROM tasks t
	JOIN projects p ON p.id = t.project_id
	WHERE p.target_workspace_id IS NOT NULL
	  AND t.stage='in_progress' AND t.claim_token IS NOT NULL
	GROUP BY 1`

// liveClaimsByWorkspace runs liveClaimsByWorkspaceSQL (the default
// countLiveClaims).
func (w *boardPresenceWatchdog) liveClaimsByWorkspace(ctx context.Context) (map[string]int, error) {
	rows, err := w.cfg.pool.Query(ctx, liveClaimsByWorkspaceSQL)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	claims := map[string]int{}
	for rows.Next() {
		var ws string
		var n int
		if err := rows.Scan(&ws, &n); err != nil {
			return nil, err
		}
		claims[ws] = n
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return claims, nil
}

// observeGap feeds the presence-gap tracker (#2688) and announces its
// down edges. Observe-only: a failed count leaves the gauges at their
// last values (retried next tick), ticks the observe-failure counter
// (the metric's own blindness signal — a held down=0 may be a stale
// "ok") and never touches the arm's writes.
func (w *boardPresenceWatchdog) observeGap(ctx context.Context, chans []presenceChannelRow, now time.Time) {
	if w.gap == nil {
		return
	}
	count := w.countLiveClaims
	if count == nil {
		count = w.liveClaimsByWorkspace
	}
	claims, err := count(ctx)
	if err != nil {
		boardPresenceGapObserveFailuresCounter.WithLabelValues(presenceGapStageClaimCount).Inc()
		w.warn("board presence watchdog: live-claim count failed (presence-gap metric not refreshed this tick)",
			"error", err.Error())
		return
	}
	obs := make([]presenceGapObservation, 0, len(chans))
	for _, ch := range chans {
		obs = append(obs, presenceGapObservation{workspaceID: ch.workspaceID, lastBeat: ch.lastBeat, liveClaims: claims[ch.workspaceID]})
	}
	for _, e := range w.gap.observe(now, w.cfg.channelStaleAfter, obs) {
		switch {
		case e.to == board.PresenceStateDown:
			w.warn("board presence watchdog: presence gap — channel down with live claims (agentd is not publishing)",
				"workspace", e.workspaceID, "live_claims", e.state.liveClaims,
				"down_since", e.state.since.UTC().Format(time.RFC3339), "last_beat_age", e.state.lastBeatAge.Round(time.Second).String())
		case e.from == board.PresenceStateDown:
			nextState := e.to
			if nextState == "" {
				nextState = "untracked"
			}
			w.info("board presence watchdog: presence gap cleared",
				"workspace", e.workspaceID, "now", nextState)
		}
	}
}

// inFlightClaims selects the workspace's arm-eligible claims (the
// ladder's own perimeter: in_progress + live token + not paused + not
// already an owner question).
const inFlightClaimsSQL = `
	SELECT t.id, t.project_id FROM tasks t
	JOIN projects p ON p.id = t.project_id
	WHERE p.target_workspace_id = $1::uuid
	  AND t.stage='in_progress' AND t.claim_token IS NOT NULL
	  AND NOT t.paused AND NOT t.pending_input`

// freezeWindow is how close to expiry a claim must be before the freeze
// renews it (renewing every tick would mint an audit row per tick; the
// belt renews only claims about to lapse inside two ticks).
func (w *boardPresenceWatchdog) freezeWindow() time.Duration {
	return 2 * w.cfg.interval
}

// freezeWorkspaceClaims renews-in-place the workspace's nearly-expiring
// in-flight claims (the suspension-freeze write shape, source
// channel_down — audited once per task per episode via the
// lastBeat-keyed event id).
func (w *boardPresenceWatchdog) freezeWorkspaceClaims(ctx context.Context, ch presenceChannelRow, age time.Duration) {
	rows, err := w.cfg.pool.Query(ctx, inFlightClaimsSQL+`
		AND t.lease_expires_at < now() + make_interval(secs=>$2::float8)`,
		ch.workspaceID, w.freezeWindow().Seconds())
	if err != nil {
		w.warn("board presence watchdog: freeze scan failed", "workspace", ch.workspaceID, "error", err.Error())
		return
	}
	type claim struct{ id, project string }
	var claims []claim
	for rows.Next() {
		var c claim
		if err := rows.Scan(&c.id, &c.project); err != nil {
			rows.Close()
			return
		}
		claims = append(claims, c)
	}
	rows.Close()
	if len(claims) == 0 {
		return
	}
	freezes := 0
	for _, c := range claims {
		tx, err := w.cfg.pool.Begin(ctx)
		if err != nil {
			return
		}
		tag, err := tx.Exec(ctx, `
			UPDATE tasks SET lease_expires_at=now()+make_interval(secs=>$2::float8), updated_at=now()
			WHERE id=$1 AND stage='in_progress' AND claim_token IS NOT NULL AND NOT paused AND NOT pending_input`,
			c.id, w.cfg.lease.Seconds())
		if err != nil || tag.RowsAffected() == 0 {
			_ = tx.Rollback(ctx)
			continue
		}
		// One audit row per task per channel-down episode (the
		// lastBeat key): the freeze is named, bounded, and visible —
		// never a silent renewal.
		evtID := fmt.Sprintf("reconciler:channelfreeze:%s:%d", c.id, ch.lastBeat.Unix())
		if err := recordBoardWatchdogEvent(ctx, tx, c.project, evtID, "presence_freeze", c.id, map[string]any{
			"task_id":        c.id,
			"source":         "channel_down",
			"channel_age":    age.String(),
			"last_beat_at":   ch.lastBeat.UTC().Format(time.RFC3339),
			"agentd_episode": ch.lastBeat.Unix(),
		}); err != nil {
			_ = tx.Rollback(ctx)
			continue
		}
		if err := tx.Commit(ctx); err != nil {
			continue
		}
		freezes++
	}
	if freezes > 0 {
		boardPresenceChannelFreezes.Add(int64(freezes))
		w.warn("board presence watchdog: channel down — claims frozen (renew-in-place, bounded)",
			"workspace", ch.workspaceID, "frozen", freezes, "channel_age", age.String())
	}
}

// escalateWorkspaceClaims lands the ChannelDownEscalation bound: rows
// still frozen 2h past the last beat become the owner question (origin
// stale_presence — the publisher-stopped class; the wait_reason names
// the channel-down shape).
func (w *boardPresenceWatchdog) escalateWorkspaceClaims(ctx context.Context, ch presenceChannelRow, beatKey int64, age time.Duration) {
	rows, err := w.cfg.pool.Query(ctx, inFlightClaimsSQL, ch.workspaceID)
	if err != nil {
		w.warn("board presence watchdog: escalation scan failed", "workspace", ch.workspaceID, "error", err.Error())
		return
	}
	type claim struct{ id, project string }
	var claims []claim
	for rows.Next() {
		var c claim
		if err := rows.Scan(&c.id, &c.project); err != nil {
			rows.Close()
			return
		}
		claims = append(claims, c)
	}
	rows.Close()
	reason := fmt.Sprintf("presence channel down since %s (%s past the last heartbeat, past the %s escalation bound) — agentd is not publishing; decide (restore the pod, re-pool the claim, or release it)",
		ch.lastBeat.UTC().Format(time.RFC3339), age.Round(time.Second), w.cfg.channelEscalation)
	escalated := 0
	for _, c := range claims {
		tx, err := w.cfg.pool.Begin(ctx)
		if err != nil {
			return
		}
		tag, err := tx.Exec(ctx, `
			UPDATE tasks SET pending_input=true, pending_origin='stale_presence', wait_on='user', wait_reason=$2, updated_at=now()
			WHERE id=$1 AND stage='in_progress' AND claim_token IS NOT NULL AND NOT paused AND NOT pending_input`,
			c.id, reason)
		if err != nil || tag.RowsAffected() == 0 {
			_ = tx.Rollback(ctx)
			continue
		}
		evtID := fmt.Sprintf("reconciler:presenceescalate:%s:%d", c.id, beatKey)
		if err := recordBoardWatchdogEvent(ctx, tx, c.project, evtID, "presence_escalation", c.id, map[string]any{
			"task_id":      c.id,
			"origin":       "stale_presence",
			"channel_age":  age.String(),
			"last_beat_at": ch.lastBeat.UTC().Format(time.RFC3339),
			"wait_reason":  reason,
		}); err != nil {
			_ = tx.Rollback(ctx)
			continue
		}
		if err := tx.Commit(ctx); err != nil {
			continue
		}
		escalated++
	}
	if escalated > 0 {
		boardPresenceChannelEscalates.Add(int64(escalated))
		w.warn("board presence watchdog: channel-down escalation bound reached — owner questions filed",
			"workspace", ch.workspaceID, "escalated", escalated, "channel_age", age.String())
	}
}

// ceilingArm escalates fresh authority-class mid_turn rows past the
// MidTurnCeiling to origin stuck_turn (the 4h owner question). The join
// resolves the task's assignee PHRASE through session_index to the
// presence row's raw harness id (the same lookup every board comms seam
// rides); pi rows never drive it (harness-class filtered — §3.5).
func (w *boardPresenceWatchdog) ceilingArm(ctx context.Context) {
	rows, err := w.cfg.pool.Query(ctx, `
		SELECT t.id, t.project_id, sp.turn_started_at
		FROM tasks t
		JOIN projects p ON p.id = t.project_id
		JOIN session_index si ON lower(si.short_id)=lower(t.assignee_session)
			AND si.workspace_id = p.target_workspace_id::text AND si.deleted_at IS NULL
		JOIN session_presence sp ON sp.session_id = si.session_id
			AND sp.workspace_id = p.target_workspace_id
		WHERE t.stage='in_progress' AND t.claim_token IS NOT NULL AND NOT t.paused AND NOT t.pending_input
		  AND sp.harness='opencode' AND sp.state='mid_turn'
		  AND sp.published_at > now() - make_interval(secs=>$1::float8)
		  AND sp.turn_started_at IS NOT NULL
		  AND sp.turn_started_at < now() - make_interval(secs=>$2::float8)`,
		w.cfg.freshness.Seconds(), w.cfg.ceiling.Seconds())
	if err != nil {
		w.warn("board presence watchdog: ceiling scan failed", "error", err.Error())
		return
	}
	type stuck struct {
		id, project string
		turnStart   time.Time
	}
	var candidates []stuck
	for rows.Next() {
		var c stuck
		if err := rows.Scan(&c.id, &c.project, &c.turnStart); err != nil {
			rows.Close()
			return
		}
		candidates = append(candidates, c)
	}
	rows.Close()
	for _, c := range candidates {
		age := time.Since(c.turnStart).Round(time.Second)
		reason := fmt.Sprintf("stuck turn: the worker session has been mid_turn for %s (past the %s ceiling) with no stage transition — activity-without-progress is an owner question; decide (keep waiting, nudge, or release the claim)",
			age, w.cfg.ceiling)
		tx, err := w.cfg.pool.Begin(ctx)
		if err != nil {
			return
		}
		tag, err := tx.Exec(ctx, `
			UPDATE tasks SET pending_input=true, pending_origin='stuck_turn', wait_on='user', wait_reason=$2, updated_at=now()
			WHERE id=$1 AND stage='in_progress' AND claim_token IS NOT NULL AND NOT paused AND NOT pending_input`,
			c.id, reason)
		if err != nil || tag.RowsAffected() == 0 {
			_ = tx.Rollback(ctx)
			continue
		}
		evtID := fmt.Sprintf("reconciler:ceiling:%s", c.id)
		if err := recordBoardWatchdogEvent(ctx, tx, c.project, evtID, "stuck_turn_escalation", c.id, map[string]any{
			"task_id":         c.id,
			"origin":          "stuck_turn",
			"turn_started_at": c.turnStart.UTC().Format(time.RFC3339),
			"turn_age":        age.String(),
			"wait_reason":     reason,
		}); err != nil {
			_ = tx.Rollback(ctx)
			continue
		}
		if err := tx.Commit(ctx); err != nil {
			continue
		}
		boardPresenceCeilingEscalates.Add(1)
		w.warn("board presence watchdog: turn ceiling reached — owner question filed",
			"task", c.id, "turn_age", age.String())
	}
}
