// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package board

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
)

// spawn_fire.go — #2124's failed-fire record: a board spawn that dies
// before the worker's first turn must leave an EVENT, not a warn log
// and a sitting claim. Two legs, one event class:
//
//   - the IMMEDIATE leg (engine.go spawnSync): the spawner itself
//     errors — the provider-429-at-boot class (pod activation or
//     charter dispatch dying). The event mints in the claim's own
//     aftermath, idempotent per claim episode.
//   - the SWEEP leg (reconciler.go, the spawn-death scan): the spawn
//     returned a session but the worker never produced a first turn —
//     detected from the assignee's own evidence, past the
//     DeadClaimGrace bound (the honest lag cover), within one sweep
//     of the death becoming observable. Evidence classes, strongest
//     first: the session record is provably GONE (the death seam's
//     soft-deleted row — an ABSENT row is UNKNOWN since the 2026-12-20
//     storm: a lagging event-fed index and a phrase-form ref both
//     present as absent, and neither is death), or the record is
//     present but the session produced ZERO turns (the charter never
//     landed / the first turn never started — a live quiet worker
//     always shows the charter's message in the counter, so
//     positive-zero on a PRESENT row is the boot-death signature). The
//     stored ref is resolved (phrase→raw) BEFORE either consult (the
//     redispatchBounce parity — a phrase consults its registry row's
//     raw id, and an unresolved phrase hits the seams' honest-unknown
//     arm: skipped, never a verdict). A consult error skips the row
//     this sweep — unknown is never death, never zero, never a fire.
//
// The event is a RECORD, never a state change: the claim still sits,
// the lease-lapse ladder still owns convergence (a spawn failure never
// revokes the claim — R9's design). What changes is visibility: the
// audit trail answers "what happened to attempt N" with a row, the
// failed-fire counter answers "how often is the provider eating our
// boots" with a scrape.
//
// The same file carries the DEAD-CLAIM ESCAPE's consult helper: the
// #2124 grace loop's other half. A provably-dead claimant (no session
// record) past expiry+grace is deposable without force even while the
// lease reads unexpired — see depose.go's guard and deadClaimEscape
// below.

// ActionSpawnFailed is the failed-fire board event's action: one row
// per claim episode whose claim-then-spawn leg died before the
// worker's first turn (spawner error, record gone, or never turned).
const ActionSpawnFailed = "spawn_failed"

// Spawn-fire evidence reasons (the payload's reason field).
const (
	// SpawnReasonError: the spawner returned an error (the immediate
	// leg — pod activation / charter dispatch / the provider's 429).
	SpawnReasonError = "spawn_error"
	// SpawnReasonRecordGone: the assignee's session record provably no
	// longer exists (the authoritative consult answered gone).
	SpawnReasonRecordGone = "session_record_gone"
	// SpawnReasonZeroTurns: the assignee's record is present but the
	// session produced zero turns past the grace bound (the charter
	// never landed or the first turn never started).
	SpawnReasonZeroTurns = "zero_turn_evidence"
)

// AssigneeDeathSource is the provably-dead consult: whether an
// assignee session's record provably no longer exists ("no session
// record / no process" — session_metadata/session_read answering
// not-found). Distinct from AssigneeLivenessSource's honesty mapping
// (row-absent → no-evidence, because the index can lag): this seam is
// the AUTHORITATIVE record check, and its answers gate the #2124
// dead-claim escape (depose past expiry+grace) and sharpen the
// spawn-death scan's evidence class. An error is UNKNOWN — never
// death; the safe direction on an unanswerable question.
type AssigneeDeathSource interface {
	// SessionRecordGone reports whether the session record provably no
	// longer exists (absent or deleted). err != nil means the question
	// is unanswerable — the caller must treat that as NOT dead.
	SessionRecordGone(ctx context.Context, sessionID string) (gone bool, err error)
}

// WithDeathSource installs the provably-dead consult. Nil (or absent)
// is the inert contract: no escape, no record-gone evidence — today's
// semantics byte-identical.
func WithDeathSource(src AssigneeDeathSource) Option {
	return func(s *Service) { s.death = src }
}

// spawnFireCandidate is one scan-pass row that minted (or considered
// minting) a failed-fire event.
type spawnFireCandidate struct {
	taskID, shortID, projectID string
	assignee, token, reason    string
	consulted                  string // the raw id the consults actually ran on (phrase-resolved)
	attempts                   int
}

// spawnFailedEventID is the deterministic episode key: one row per
// claim episode, whichever leg mints it (a re-extended lease cannot
// double-mint — the id rides the CLAIM TOKEN, not the moving expiry).
func spawnFailedEventID(prefix, taskID, claimToken string) string {
	return prefix + "spawn_failed:" + taskID + ":" + claimToken
}

// recordSpawnFailedEvents writes the scan's failed-fire rows in ONE
// transaction (deterministic ids, ON CONFLICT DO NOTHING — a re-swept
// or re-extended episode converges to the single row). Best-effort at
// the sweep's posture: a write failure WARNs and the next sweep
// re-converges; the scan NEVER fails the sweep for an audit row.
func (s *Service) recordSpawnFailedEvents(ctx context.Context, fires []spawnFireCandidate) int {
	if len(fires) == 0 {
		return 0
	}
	tx, err := s.store.pool.Begin(ctx)
	if err != nil {
		slog.WarnContext(ctx, "board: spawn-fire record tx failed (next sweep re-converges)",
			"error", err.Error())
		return 0
	}
	defer func() { _ = tx.Rollback(ctx) }()
	sys := Actor{Kind: ActorSystem, Surface: SurfaceReconciler}
	pending := make([]Event, 0, len(fires))
	// minted counts rows that LANDED this pass — the deduped replay of
	// an already-recorded episode is inert (ON CONFLICT DO NOTHING
	// returns no row), and the counter/FailedSpawns must stay
	// per-EPISODE (review r1: a stuck grace-loop claimant must not
	// inflate the provider-eating-boots scrape every sweep).
	minted := 0
	for _, f := range fires {
		evt, err := recordEventTx(ctx, tx, f.projectID, spawnFailedEventID("reconciler:", f.taskID, f.token),
			ActionSpawnFailed, "task", f.taskID, sys, map[string]any{
				"task_id": f.taskID, "short_id": f.shortID, "assignee": f.assignee,
				"consulted_id": f.consulted,
				"claim_token":  f.token, "attempts": f.attempts, "reason": f.reason,
				"surface": "spawn_death_scan",
			})
		if err != nil {
			slog.WarnContext(ctx, "board: spawn-fire event write failed (next sweep re-converges)",
				"taskId", f.taskID, "error", err.Error())
			return 0
		}
		if evt.ID != "" {
			pending = append(pending, evt)
			minted++
		}
	}
	if err := s.commitPublishing(ctx, tx, pending...); err != nil {
		slog.WarnContext(ctx, "board: spawn-fire event commit failed (next sweep re-converges)",
			"error", err.Error())
		return 0
	}
	return minted
}

// spawnFireScan is the sweep's spawn-death detection pass (#2124, the
// sweep leg): every claimed in_progress row past the grace bound is
// consulted — record gone (the death seam) or never-turned (the turn
// evidence seam) mints the failed-fire event. Runs FIRST in the sweep
// so the event lands within one sweep of the death becoming
// observable, before RC1's ladder converges the row away. Inert
// without the seams (the nil contract — the existing suite's posture
// unchanged); a consult error skips the row (unknown is never death,
// never a fire).
func (s *Service) spawnFireScan(ctx context.Context) (int, error) {
	if s.death == nil && s.turnEvidence == nil {
		return 0, nil // no evidence source: nothing is provably dead
	}
	rows, err := s.q().Query(ctx, `
		SELECT t.id, COALESCE(t.short_id,''), t.project_id, COALESCE(t.assignee_session,''),
			COALESCE(t.claim_token::text,''), t.attempts
		FROM tasks t
		WHERE t.stage='in_progress' AND t.assignee_session IS NOT NULL AND t.claim_token IS NOT NULL
			AND NOT t.pending_input
			AND t.stage_entered_at < now() - make_interval(secs=>$1::float8)`,
		s.cfg.deadClaimGraceOrDefault().Seconds())
	if err != nil {
		return 0, err
	}
	var candidates []spawnFireCandidate
	for rows.Next() {
		var f spawnFireCandidate
		if err := rows.Scan(&f.taskID, &f.shortID, &f.projectID, &f.assignee, &f.token, &f.attempts); err != nil {
			rows.Close()
			return 0, err
		}
		candidates = append(candidates, f)
	}
	if err := rows.Err(); err != nil {
		return 0, err
	}
	rows.Close()

	var fires []spawnFireCandidate
	for _, f := range candidates {
		if f.token == "" || f.assignee == "" {
			continue // tokenless/identity-less: no episode key, no event
		}
		// The consults are raw-keyed (session_index.session_id): resolve
		// the stored ref BEFORE consulting — the redispatchBounce parity
		// (stage.go resolveImplementerRef). The 2026-12-20 storm minted
		// session_record_gone verdicts on PHRASE-form assignees: a phrase
		// is never a session_id row, so the death consult's absent-row
		// arm read as "provably gone" for a session the consult never
		// actually looked up. An unresolved phrase (no live session
		// holds it) keeps the stored ref and hits the seams'
		// honest-unknown arm — skipped this sweep, never a verdict
		// (unknown is never death, never zero).
		consulted := s.resolveImplementerRef(ctx, f.taskID, f.assignee)
		f.consulted = consulted
		reason := ""
		if s.death != nil {
			gone, derr := s.death.SessionRecordGone(ctx, consulted)
			if derr != nil {
				slog.WarnContext(ctx, "board: spawn-death consult unreadable — skipping the row this sweep",
					"taskId", f.taskID, "error", derr.Error())
				continue
			}
			if gone {
				reason = SpawnReasonRecordGone
			}
		}
		if reason == "" && s.turnEvidence != nil {
			turns, terr := s.turnEvidence.SessionTurnEvidence(ctx, consulted)
			if terr != nil {
				slog.WarnContext(ctx, "board: turn-evidence consult unreadable — skipping the row this sweep",
					"taskId", f.taskID, "error", terr.Error())
				continue
			}
			if turns <= 0 {
				reason = SpawnReasonZeroTurns
			}
		}
		if reason == "" {
			continue
		}
		f.reason = reason
		fires = append(fires, f)
	}
	minted := s.recordSpawnFailedEvents(ctx, fires)
	for i := 0; i < minted; i++ {
		spawnFiresFailed.Inc()
	}
	return minted, nil
}

// recordSpawnFailureImmediate is the IMMEDIATE leg (engine.go
// spawnSync): the spawner itself errored — the event mints in the
// claim's own aftermath, on its own transaction (the async spawn
// goroutine outlives the caller's context; the write is best-effort
// with a WARN, exactly the lease-heals posture of the spawn itself).
// A typed REFUSAL (SpawnRefusedError — the pod's model pre-flight
// refused the spawn, tsk-cloven-loggia-thirsts) classifies the episode
// spawn_refused (a config defect to fix, not an outage to ride out)
// and dresses the story's wait_reason in the same transaction, so the
// board row itself answers "why is there no worker" instead of the
// claim sitting quietly through lease-quiet/nudge cycles until the
// terminus.
func (s *Service) recordSpawnFailureImmediate(ctx context.Context, claim *Claim, spawnErr error) {
	if claim == nil || claim.ClaimToken == "" {
		return
	}
	var refused *SpawnRefusedError
	reason := SpawnReasonError
	isRefusal := errors.As(spawnErr, &refused)
	if isRefusal {
		reason = SpawnReasonRefused
	}
	tx, err := s.store.pool.Begin(ctx)
	if err != nil {
		slog.WarnContext(ctx, "board: failed-spawn event tx failed (no audit row for this boot death)",
			"taskId", claim.TaskID, "error", err.Error())
		return
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var shortID string
	var attempts int
	if err := tx.QueryRow(ctx,
		`SELECT COALESCE(short_id,''), attempts FROM tasks WHERE id=$1`, claim.TaskID).
		Scan(&shortID, &attempts); err != nil && err != pgx.ErrNoRows {
		slog.WarnContext(ctx, "board: failed-spawn event row read failed (no audit row for this boot death)",
			"taskId", claim.TaskID, "error", err.Error())
		return
	}
	sys := Actor{Kind: ActorSystem, Surface: "engine"}
	payload := map[string]any{
		"task_id": claim.TaskID, "short_id": shortID, "assignee": "",
		"claim_token": claim.ClaimToken, "attempts": attempts,
		"reason": reason, "detail": spawnErr.Error(),
		"surface": "spawn_sync",
	}
	if isRefusal {
		payload["refusal_code"] = refused.Code
		payload["refusal_detail"] = refused.Detail
	}
	evt, err := recordEventTx(ctx, tx, claim.ProjectID, spawnFailedEventID("engine:", claim.TaskID, claim.ClaimToken),
		ActionSpawnFailed, "task", claim.TaskID, sys, payload)
	if err != nil {
		slog.WarnContext(ctx, "board: failed-spawn event write failed (no audit row for this boot death)",
			"taskId", claim.TaskID, "error", err.Error())
		return
	}
	if isRefusal {
		// The story row itself carries the typed refusal (the operator
		// surface — the event is the audit row, the wait_reason is the
		// board read). Same transaction: the event and the dress land
		// together or not at all.
		if _, err := tx.Exec(ctx, `
			UPDATE tasks SET wait_reason=$2, updated_at=now()
			WHERE id=$1 AND claim_token=$3`,
			claim.TaskID, composeSpawnRefusalWaitReason(refused), claim.ClaimToken); err != nil {
			slog.WarnContext(ctx, "board: failed to dress the spawn-refusal wait_reason (the event still records it)",
				"taskId", claim.TaskID, "error", err.Error())
		}
	}
	if err := s.commitPublishing(ctx, tx, evt); err != nil {
		slog.WarnContext(ctx, "board: failed-spawn event commit failed (no audit row for this boot death)",
			"taskId", claim.TaskID, "error", err.Error())
		return
	}
	spawnFiresFailed.Inc()
}

// deadClaimEscape answers depose.go's #2124 escape: is this claim's
// assignee PROVABLY dead, past the mint-anchored expiry+grace bound?
// The bound anchors at the claim MINT (stage_entered_at +
// LeaseDuration + DeadClaimGrace) — the one timestamp the nudge
// wake-loop's re-extension cannot move — so a young claim keeps its
// full grace (index lag and spawn latency can never escape-depose a
// fresh claim) and an old claim whose assignee's record is provably
// gone is actionable NOW, not after the next re-extension. Consult
// UNKNOWN (seam error or absent) is never death: the safe direction
// stays today's refusal.
func (s *Service) deadClaimEscape(ctx context.Context, cur *Task) bool {
	if cur == nil || cur.AssigneeSession == "" {
		return false // identity-less: no one to prove dead
	}
	bound := cur.StageEnteredAt.
		Add(s.cfg.LeaseDuration).
		Add(s.cfg.deadClaimGraceOrDefault())
	if !time.Now().UTC().After(bound) {
		return false // the claim's own window has not elapsed
	}
	if s.death == nil {
		return false // inert seam: today's semantics
	}
	gone, err := s.death.SessionRecordGone(ctx, cur.AssigneeSession)
	if err != nil {
		slog.WarnContext(ctx, "board: dead-claim consult unreadable — the escape stays closed (the unanswerable question does not depose)",
			"taskId", cur.ID, "error", err.Error())
		return false
	}
	return gone
}
