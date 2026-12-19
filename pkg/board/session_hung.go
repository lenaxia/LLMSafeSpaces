// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package board

// session_hung.go — the D6 hang's manager-facing wake source (the
// 2026-12-14 incident): the proxy sweep's unattended-escalation
// (escalateHungs, D6/#998) logged "session hung (notify-only)" SEVEN
// times across 2.5h and NOTHING acted — the orchestrator received zero
// wakes, its workers sat hung for 2–3h, and a verified story stalled
// behind the hang. The notify-only design assumed a human reading the
// log line.
//
// This store is the WAKE leg: when the sweep fires its (unchanged,
// notify-only) workspace.alert, it also records ONE board event here —
// action session_hung, item kind task — carrying the hung session's
// identity, the hang metrics (oldest busy / message silence / the busy
// set), and the claim's story (task_id + short_id). The event rides the
// SAME post-commit publisher chain every story transition uses, so the
// subscription matcher fans it out to the containing epic's and
// project's subscribers (the #2311 hierarchical fan-out) and the wake
// worker delivers it into the manager's session over the V1 seam — the
// exact surface the orchestrator already listens on.
//
// Deliberately NO state change: D6's policy is notify-only, and it
// stays notify-only. The task row is never touched — no park, no stage
// move, no claim release, no attempt burn (the escalation's execution
// posture is a separate decision). The wake is advisory: a persistent
// hang re-alerts per the sweep's cooldown window, and the event id is
// deterministic per (task, claim, window bucket) so concurrent replica
// sweeps dedup to ONE event — one wake per window, the subscriber's
// redelivery key end to end.
//
// The resolution mirrors RecordGenerationUnhealthy's exactly (the
// sibling escalation arm): workspace-scoped, the assignee's LIVE
// claimed in_progress row only (claim_token present, not paused, not
// parked, not event-waiting) — a hung session holding no claim (a user
// chat, a parked row) has no story to ride and no manager subscribed
// anywhere; the SSE alert remains that session's surface.

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// ActionSessionHung is the D6 sweep's board event action (the matcher's
// wake vocabulary entry — SubEventSessionHung).
const ActionSessionHung = "session_hung"

// sessionHungEventWindow bounds the event id's bucket (one wake per
// window). It must mirror the proxy sweep's re-alert cooldown
// (busyAlertCooldown, 30m): the workspace.alert re-fires each window,
// and the manager's wake re-fires with it — a persistent hang re-wakes
// its subscribers rather than going silent after the first notification.
// Var for tests; SessionHungEventWindow reads it for the parity pin.
var sessionHungEventWindow = 30 * time.Minute

// SessionHungEventWindow reports the store's event window (the parity
// pin reads it; the production value must stay cooldown-shaped).
func SessionHungEventWindow() time.Duration { return sessionHungEventWindow }

// SessionHungIn is one escalation's wake request (the sweep's evidence,
// verbatim — the statusz shape).
type SessionHungIn struct {
	// SessionID is the hung session's identity (the oldest-busy
	// session the alert named — the raw harness id, the claim's own
	// assignee_session space).
	SessionID string
	// OldestBusySeconds is the workspace's oldest busy age (the
	// sweep's headline metric).
	OldestBusySeconds int
	// LastProgressSeconds is the workspace-max message silence (the
	// #1685 evidence window).
	LastProgressSeconds int
	// BusyAges is the busy set (the evidence's full shape; nil → []).
	BusyAges []int
}

// SessionHungOutcome reports what the record did. Acted=false covers
// every no-op (no claimable row, the dedup window re-record) — the
// sweep logs nothing for a session with no story to ride.
type SessionHungOutcome struct {
	Acted     bool
	TaskID    string
	ShortID   string
	ProjectID string
}

// SessionHungStore is the D6 wake's platform arm over the board pool.
type SessionHungStore struct {
	pool      *pgxpool.Pool
	publisher EventPublisher
}

// NewSessionHungStore constructs the store over the shared board pool.
func NewSessionHungStore(pool *pgxpool.Pool) *SessionHungStore {
	return &SessionHungStore{pool: pool}
}

// SetEventPublisher installs the post-commit publish hook (the SSE/bus
// plane and, wrapped above it, the subscription matcher — the SAME
// chain story transitions ride). Nil (the default) = the event lands in
// board_events only — the ledger is always written, the fan-out is
// optional.
func (s *SessionHungStore) SetEventPublisher(p EventPublisher) {
	if s == nil {
		return
	}
	s.publisher = p
}

// PublisherInstalled reports whether the post-commit publish hook is
// wired (the boot-wiring pin's acceptance edge: the store's publisher
// MUST be non-nil on the real New→Run path — New()'s eager evaluation
// runs before proxyHandler.Start() mounts the SSE broker and installs
// nothing; the Run() post-Start re-install is what arms the fan-out).
func (s *SessionHungStore) PublisherInstalled() bool {
	return s != nil && s.publisher != nil
}

// sessionHungDetail renders the wake's detail line (the compose reads
// it verbatim — the subscriber learns the session identity and the
// metrics without a board read). The writer owns the wording.
func sessionHungDetail(in SessionHungIn) string {
	return fmt.Sprintf("hung worker session %s: busy %ds, no message progress %ds (policy notify-only — stop or resume the workspace session manually)",
		in.SessionID, in.OldestBusySeconds, in.LastProgressSeconds)
}

// RecordSessionHung resolves the hung session's claimed row
// (workspace-scoped — a pod can never act on another tenant's claim)
// and records the session_hung audit event carrying the identity, the
// metrics, and the story. Deterministic per (task, claim, window
// bucket): a re-record inside the window is a dedup no-op (one row, one
// wake). Returns the outcome; Acted=false covers every no-op.
func (s *SessionHungStore) RecordSessionHung(ctx context.Context, workspaceID string, in SessionHungIn) (SessionHungOutcome, error) {
	if s == nil || s.pool == nil {
		return SessionHungOutcome{}, errors.New("board: session-hung store unwired")
	}
	if workspaceID == "" {
		return SessionHungOutcome{}, errors.New("board: session-hung wake requires workspaceID")
	}
	if in.SessionID == "" {
		return SessionHungOutcome{}, errors.New("board: session-hung wake requires sessionId")
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return SessionHungOutcome{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var taskID, projectID, claimToken, shortID string
	err = tx.QueryRow(ctx, `
		SELECT t.id, t.project_id, t.claim_token, t.short_id
		FROM tasks t JOIN projects p ON p.id = t.project_id
		WHERE p.target_workspace_id = $1::uuid
		  AND t.assignee_session = $2
		  AND t.stage = 'in_progress'
		  AND t.claim_token IS NOT NULL
		  AND NOT t.paused
		  AND NOT t.pending_input
		  AND t.wait_on IS DISTINCT FROM 'event'
		ORDER BY t.updated_at DESC
		LIMIT 1`,
		workspaceID, in.SessionID).Scan(&taskID, &projectID, &claimToken, &shortID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return SessionHungOutcome{}, nil // no claimable row — the no-op posture
		}
		return SessionHungOutcome{}, err
	}

	ages := in.BusyAges
	if ages == nil {
		ages = []int{}
	}
	payload := map[string]any{
		"task_id":               taskID,
		"short_id":              shortID,
		"session_id":            in.SessionID,
		"oldest_busy_seconds":   in.OldestBusySeconds,
		"last_progress_seconds": in.LastProgressSeconds,
		"busy_ages":             ages,
		"policy":                "notify_only",
		"detail":                sessionHungDetail(in),
	}
	// The id's window bucket: two replicas sweeping the same hang inside
	// one cooldown window land on the same id (the board_events PK
	// dedups them); the NEXT window's re-alert gets a fresh id and a
	// fresh wake — the persistent hang stays audible.
	bucket := time.Now().UTC().UnixNano() / int64(sessionHungEventWindow)
	evtID := fmt.Sprintf("reconciler:session_hung:%s:%s:%d", taskID, claimToken, bucket)
	evt, err := recordEventTx(ctx, tx, projectID, evtID, ActionSessionHung, "task", taskID,
		Actor{Kind: ActorSystem, Surface: SurfaceReconciler}, payload)
	if err != nil {
		return SessionHungOutcome{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return SessionHungOutcome{}, err
	}
	// Post-commit publish: the committed view rides the same publisher
	// chain every other board event uses (the matcher's consult and the
	// SSE plane see ONE canonical shape, not a private INSERT). A dedup
	// no-op (evt.ID empty — the row already existed) publishes nothing.
	if s.publisher != nil && evt.ID != "" {
		s.publisher(evt)
	}
	// Acted reports the PUBLISH truth, not the resolve truth: a dedup
	// no-op landed nothing on any subscriber, and the sweep's log line
	// must never claim "wake published" when nothing published (the
	// 2026-12-14 defect class — lying log lines — must not re-enter
	// through this seam; the cross-replica path is REAL: the per-replica
	// sweep cooldowns are in-memory while the window bucket is shared
	// DB state). Acted=false covers the no-claim no-op AND the dedup
	// re-record; the session identity still resolved either way.
	return SessionHungOutcome{Acted: evt.ID != "", TaskID: taskID, ShortID: shortID, ProjectID: projectID}, nil
}
