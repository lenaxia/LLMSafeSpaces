// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package board

// generation_health.go — the empty-turn circuit breaker's platform arm
// (2026-12-13 provider-exhaustion incident). Detection is agentd-side
// (the harness folds count consecutive zero-part assistant turns per
// session — the surface the incident's four empty turns were invisible
// on); the PARKING is platform-side: when the breaker fires, the
// worker's claim lands here and the row parks as pending_input origin
// provider_unhealthy with the typed condition as the wait reason —
// "provider/generation unhealthy: <last provider error>".
//
// Why parking (and not a merely-recorded event): a pending_input row
// suspends the claim lifecycle (depose.go's guard and the re-claim
// ladder both refuse) — attempts STOP BURNING the moment the breaker
// trips, instead of the incident's shape (lease-quiet, re-claim, +1
// attempt, another empty turn, four stories failed with empty
// overlays). The typed condition is the escalation's CAUSE: the
// waiting section renders wait_reason verbatim, so the owner question
// carries its own diagnosis and the pending_input exits (the manager's
// resume / requeue) remain the only ways forward.
//
// Idempotence: the audit event is deterministic per claim episode
// (task + claim token) — a re-trip on the same episode is an
// ON CONFLICT no-op; the row UPDATE is guarded on the same claim token,
// so a report that lands AFTER a re-claim can never park the NEW
// episode with the OLD one's verdict. A report for a session with no
// claimable row (user chats, already-parked rows, terminal stages)
// is parked=false — a no-op, never an error: the breaker fires at the
// trip boundary only, the platform is the arbiter of what holds a
// claim.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// ActionGenerationUnhealthy is the breaker's board event action: one
// row per claim episode whose worker produced N consecutive zero-part
// assistant turns (the attempt ledger records WHY the episode stalled,
// not just that it did).
const ActionGenerationUnhealthy = "generation_unhealthy"

// GenerationUnhealthyCausePrefix is the typed condition's prefix (the
// AC's shape: "provider/generation unhealthy: <last provider error>").
const GenerationUnhealthyCausePrefix = "provider/generation unhealthy: "

// GenerationUnhealthyCauseDefault is the cause suffix when the harness
// folds observed no provider error text (the silent empty-completion
// shape — some gateways answer an exhausted backend with a 200 and an
// empty body).
const GenerationUnhealthyCauseDefault = "generation produced no content (empty assistant turn)"

// generationCauseMaxBytes bounds the machine-composed wait reason (the
// textguard's wait_reason cap — the column itself is uncapped TEXT,
// the house posture for guarded prose).
const generationCauseMaxBytes = 512

// ErrGenerationWireDrift is the wire-vocabulary refusal (the presence
// arm's posture): the POST body is out of contract.
var ErrGenerationWireDrift = errors.New("board: generation-unhealthy report out of wire contract")

// GenerationUnhealthyIn is one breaker trip's wire body.
type GenerationUnhealthyIn struct {
	// SessionID is the harness session that produced the empty turns
	// (the platform resolves the claim by assignee).
	SessionID string `json:"sessionId"`
	// ConsecutiveEmptyTurns is the breaker's observed streak at trip
	// time (>= 1).
	ConsecutiveEmptyTurns int `json:"consecutiveEmptyTurns"`
	// LastProviderError is the last observed provider error text,
	// VERBATIM ("" when the harness saw none).
	LastProviderError string `json:"lastProviderError"`
}

// GenerationCause composes the typed condition's reason text (the
// prefix + the verbatim error, else the canonical empty-turn reason).
// Machine-composed at the store edge, so it is length-bounded here
// rather than guarded at a verb.
func GenerationCause(lastProviderError string) string {
	suffix := lastProviderError
	if suffix == "" {
		suffix = GenerationUnhealthyCauseDefault
	}
	if len(suffix) > generationCauseMaxBytes {
		suffix = suffix[:generationCauseMaxBytes]
	}
	return GenerationUnhealthyCausePrefix + suffix
}

// GenerationStore is the breaker's platform arm over the board pool.
type GenerationStore struct {
	pool *pgxpool.Pool
}

// NewGenerationStore constructs the store over the shared board pool.
func NewGenerationStore(pool *pgxpool.Pool) *GenerationStore {
	return &GenerationStore{pool: pool}
}

// validateGenerationReport enforces the wire vocabulary at the writer.
func validateGenerationReport(in GenerationUnhealthyIn) error {
	if in.SessionID == "" {
		return fmt.Errorf("%w: sessionId required", ErrGenerationWireDrift)
	}
	if in.ConsecutiveEmptyTurns < 1 {
		return fmt.Errorf("%w: consecutiveEmptyTurns must be >= 1", ErrGenerationWireDrift)
	}
	return nil
}

// RecordGenerationUnhealthy resolves the assignee's claimed row
// (workspace-scoped — a pod can never park another tenant's claim) and
// parks it: pending_input=true, origin provider_unhealthy, wait_on
// user, wait_reason the typed condition. Returns parked=true when a
// live claim was parked this call; parked=false covers every no-op
// (no claim, already parked, event-wait rows, a stale-episode report
// after a re-claim). The audit event rides the same transaction,
// deterministic per claim episode.
func (s *GenerationStore) RecordGenerationUnhealthy(ctx context.Context, workspaceID string, in GenerationUnhealthyIn) (bool, error) {
	if s == nil || s.pool == nil {
		return false, errors.New("board: generation store unwired")
	}
	if workspaceID == "" {
		return false, errors.New("board: generation-unhealthy report requires workspaceID")
	}
	if err := validateGenerationReport(in); err != nil {
		return false, err
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return false, err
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
			return false, nil // no claimable row — the no-op posture
		}
		return false, err
	}

	cause := GenerationCause(in.LastProviderError)
	tag, err := tx.Exec(ctx, `
		UPDATE tasks SET pending_input=true, pending_origin=$4,
			wait_on='user', wait_reason=$2, updated_at=now()
		WHERE id=$1 AND stage='in_progress' AND claim_token=$3 AND NOT pending_input`,
		taskID, cause, claimToken, PendingOriginProviderUnhealthy)
	if err != nil {
		return false, err
	}
	if tag.RowsAffected() == 0 {
		return false, nil // the episode moved underneath the report — never park the new one with the old verdict
	}

	payload, err := json.Marshal(map[string]any{
		"task_id":                 taskID,
		"short_id":                shortID,
		"origin":                  PendingOriginProviderUnhealthy,
		"session_id":              in.SessionID,
		"consecutive_empty_turns": in.ConsecutiveEmptyTurns,
		"last_provider_error":     in.LastProviderError,
		"cause":                   cause,
	})
	if err != nil {
		return false, err
	}
	evtID := "reconciler:generation_unhealthy:" + taskID + ":" + claimToken
	actor, _ := json.Marshal(map[string]string{"kind": "system", "surface": "generation_breaker"})
	if _, err := tx.Exec(ctx, `
		INSERT INTO board_events (id, project_id, item_kind, item_id, action, actor, payload)
		VALUES ($1, $2, 'task', $3, $4, $5, $6)
		ON CONFLICT (project_id, id) DO NOTHING`,
		evtID, projectID, taskID, ActionGenerationUnhealthy, actor, payload); err != nil {
		return false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return false, err
	}
	return true, nil
}
