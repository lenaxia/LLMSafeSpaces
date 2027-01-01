// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package board

// manual_close.go — the owner/manager exit for a story whose work
// landed outside the board (owner report, thread 149): the story sits
// in backlog (or paused mid-flight) while its PR already merged, and
// the machine had no way to say so — backlog left only by a claim, and
// a paused row refused every forward write.
//
// THE MOVE: board_move_stage toStage=done with a REQUIRED reason and an
// optional PR reference, from
//   - backlog (paused or not — pause gates claiming, and this is no
//     claim), or
//   - a PAUSED in_progress / in_review row (its worker is halted; the
//     in-flight shape is reached only with a reason, so a reason-less
//     drag keeps its old task_paused / claim_token answers).
//
// THE WALLS:
//   - manager and owner surfaces only: the worker surface refuses
//     (manager_surface_only), and so does a token-bearing write or a
//     manager-surface call from the session holding the row's claim —
//     a worker never closes its own claimed story around its reviewer;
//   - never on a pending_input-flagged row (its exits are the flag's);
//   - never on a wrap-up row (board_record_wrapup_verdict closes those).
//
// THE WRITE clears is_blocked (a done row is never blocked — the close
// may finish a story whose prerequisites are open: the human's call)
// and releases only what the row holds: a backlog row holds no
// claim, so nothing is cleared, archived or freed; a paused in-flight
// row's claim ends like any →done (token + lease cleared, its sessions
// archive candidates). The Done guard (criteria + evidence) is what the
// reason replaces — a human's recorded judgment — and the criteria are
// left as they were. The →done cascade runs in full: dependents
// unblock, the epic completion seam and the anchored review settle
// fire, and the drive is poked (MoveStage).
//
// THE AUDIT: the move_stage event row carries manual_close=true, the
// reason, the PR reference and whether a claim was released; the
// board_transitions row carries the PR reference (or evidence URL) as
// its evidence.

import (
	"context"
	"strings"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/lenaxia/llmsafespaces/pkg/shortid"
)

// manualCloseReasonMax bounds the reason (human prose, rendered on the
// audit timeline).
const manualCloseReasonMax = 2000

// manualClosePRRefMax bounds the PR reference (a URL or #N; it rides
// the transition's evidence_url and the audit event verbatim).
const manualClosePRRefMax = 512

// manualCloseInput is the close's caller-supplied input.
type manualCloseInput struct {
	reason string
	prRef  string
}

func (m *manualCloseInput) hasReason() bool {
	return m != nil && strings.TrimSpace(m.reason) != ""
}

const manualCloseWorkerRefusal = "the manual close (→done outside review) is a manager or owner decision: the worker surface is denied — a worker finishes through in_review and the reviewer's verdict"

const manualCloseOwnClaimRefusal = "the manual close is not available to the worker holding this story's claim — a worker never closes its own claimed story around its reviewer"

// manualCloseTx is the arm itself. res carries the move's from/to.
func (s *Service) manualCloseTx(ctx context.Context, tx pgx.Tx, actor Actor, cur *Task, evidenceURL string, mc *manualCloseInput, res moveStageResult) (moveStageResult, nudge, error) {
	if actor.Surface == SurfaceAgent || actor.ClaimToken != "" {
		return res, nudge{}, &GuardError{Code: GuardManagerSurface, Detail: manualCloseWorkerRefusal}
	}
	if cur.ClaimToken != "" && actor.SessionID != "" && actorHoldsClaimTx(ctx, tx, actor, cur) {
		return res, nudge{}, &GuardError{Code: GuardManagerSurface, Detail: manualCloseOwnClaimRefusal}
	}
	if cur.Kind == TaskKindWrapup {
		return res, nudge{}, &GuardError{Code: GuardStage, Detail: "a wrap-up row closes through board_record_wrapup_verdict, never the manual close"}
	}
	if !mc.hasReason() {
		return res, nudge{}, &GuardError{Code: GuardInput, Detail: "backlog → done is the manual close: it requires a reason (why the story is done outside the board; optionally prRef names the PR that landed it)"}
	}
	reason := strings.TrimSpace(mc.reason)
	if utf8.RuneCountInString(reason) > manualCloseReasonMax {
		return res, nudge{}, &GuardError{Code: GuardInput, Detail: "the manual close reason exceeds 2000 characters"}
	}
	prRef := strings.TrimSpace(mc.prRef)
	if utf8.RuneCountInString(prRef) > manualClosePRRefMax {
		return res, nudge{}, &GuardError{Code: GuardInput, Detail: "the manual close prRef exceeds 512 characters"}
	}
	evidence := prRef
	if evidence == "" {
		evidence = evidenceURL
	}

	held := cur.ClaimToken != ""
	var postNudge nudge
	resulting, err := s.updateStageTx(ctx, tx, cur.ID, cur.Stage, StageDone,
		`claim_token=NULL, lease_expires_at=NULL, claim_incremented_attempts=false, claim_persona=NULL, requeued_at=NULL, is_blocked=false`+reset_overlay,
		evidence, actor)
	if err != nil {
		return res, nudge{}, err
	}
	if held {
		s.collectArchiveCandidates(&postNudge, cur, ArchiveReasonDone)
	}
	if err := s.doneCascade(ctx, tx, cur, evidence, &postNudge); err != nil {
		return res, nudge{}, err
	}
	res.ResultingStage = resulting
	res.ManualClose = true
	res.CloseReason = reason
	res.PRRef = prRef
	res.ReleasedClaim = held
	return res, postNudge, nil
}

// actorHoldsClaimTx reports whether the calling session is the claimed
// row's worker (its assignee or captured implementer). The row may
// store the platform phrase while the caller names its raw id, so a
// phrase-form ref is also compared resolved — on the held transaction
// (the #2535 one-connection discipline).
func actorHoldsClaimTx(ctx context.Context, tx pgx.Tx, actor Actor, cur *Task) bool {
	for _, ref := range []string{cur.AssigneeSession, cur.ImplementerSession} {
		if ref == "" {
			continue
		}
		if ref == actor.SessionID {
			return true
		}
		if !shortid.IsShortIDForm(ref) {
			continue
		}
		var ws string
		if err := tx.QueryRow(ctx, `SELECT target_workspace_id::text FROM projects WHERE id=$1`, cur.ProjectID).Scan(&ws); err != nil || ws == "" {
			continue
		}
		if raw, err := LookupSessionIDByPhrase(ctx, txQ{tx}, ws, ref); err == nil && raw != "" && raw == actor.SessionID {
			return true
		}
	}
	return false
}
