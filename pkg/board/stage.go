// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package board

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/lenaxia/llmsafespaces/pkg/shortid"
)

// stage.go — the stage machine (design §4.1 "Stage semantics"):
// backlog → in_progress → in_review → done is forward-moving under worker
// control, with exactly one enumerated backward transition — in_review →
// in_progress (the review bounce or RC2 closed-unmerged drift; both are
// re-claim-class writes). pending_input is enterable from in_progress/
// in_review and from the claim path (escalation); its exits are
// manager-surface-only human writes and are the ONE attempts reset.
//
// Lease lifecycle totality (§4.4): every write landing a row in
// in_progress sets/re-arms the lease in the same statement and stamps the
// claim-provenance flag in the same statement; every forward exit clears
// token+lease; pending_input keeps its token (clock suspended by the stage
// predicate); the resume is a NO-MINT preserve-case (r11 fix).

// reset_overlay is the #1813 success clause: a completed turn clears
// the failure overlay and its consecutive count.
const reset_overlay = `, failure_count=0, last_attempt_failed=false, last_failure_at=NULL`

// moveStageResult is the event payload + replay outcome.
type moveStageResult struct {
	TaskID         string `json:"task_id"`
	FromStage      string `json:"from_stage"`
	RequestedTo    string `json:"requested_to"`
	ResultingStage string `json:"resulting_stage"`
	Reclaimed      bool   `json:"reclaimed"`
	// ContinuationPending: the bounce's verdict committed but a gate holds
	// the continuation (design 0082 §4.2 rule 1, flat policy only).
	ContinuationPending bool `json:"continuation_pending,omitempty"`
	// postCommitErr is returned to the caller AFTER the transaction
	// commits (the M8 denial: the row is durably queued and the worker is
	// told to end its turn).
	postCommitErr error
}

// MoveStage is the server-arbitrated stage machine write: a drag that
// loses a race returns the authoritative outcome and the UI snaps back.
func (s *Service) MoveStage(ctx context.Context, actor Actor, taskID, shortIDOrID, toStage, evidenceURL, requestID string) (*Task, error) {
	ref := pick(taskID, shortIDOrID)
	t, err := s.resolveTaskForActor(ctx, actor, ref)
	if err != nil {
		return nil, err
	}
	p, err := s.store.resolveProject(ctx, s.q(), "", t.ProjectID)
	if err != nil {
		return nil, err
	}
	if err := requireOwner(actor, p.UserID, "task", ref); err != nil {
		return nil, err
	}
	// Stage-persona claim-then-spawn (owner directive 2026-10-24):
	// resolve the TARGET stage's persona before the transition — an
	// entry into a persona-bearing stage mints the persona claim inside
	// the same transaction (claim-before-spawn; the spawn itself rides
	// the post-commit nudge, r1-C5). nil persona = today's behavior,
	// byte-identically.
	var entryPersona *PersonaConfig
	if toStage == StageInReview {
		entryPersona = s.stagePersona(ctx, p, StageInReview)
	}
	if s.flatAdmission(ctx) {
		// design 0082 §4.6: an HTTP admission (M3, M8, a gated bounce)
		// holds its per-replica semaphore slot for the whole transaction.
		var release func()
		ctx, release = withAdmissionScope(ctx)
		defer release()
		admits := (t.PendingInput && (toStage == StageInProgress || toStage == t.Stage)) ||
			(t.Stage == StageInReview && toStage == StageInProgress)
		if admits {
			if err := s.reserveAdmissionSlot(ctx); err != nil {
				return nil, err
			}
		}
	}
	ew := &eventWriter{svc: s, projectID: p.ID, requestID: requestID, action: "move_stage", itemKind: "task", itemID: t.ID, actor: actor}
	var pendingNudge nudge
	var postCommitErr error
	_, dup, err := ew.run(ctx, func(tx pgx.Tx) (map[string]any, error) {
		res, n, err := s.moveStageTx(ctx, tx, actor, t.ID, toStage, evidenceURL, entryPersona, false)
		pendingNudge = n
		if err != nil {
			return nil, err
		}
		postCommitErr = res.postCommitErr
		return structMap(res), nil
	})
	if err != nil {
		return nil, err
	}
	// Deliveries fire only AFTER commit (r1-C5): a token handed out for a
	// mint that rolled back would strand a worker holding a dead claim.
	pendingNudge.fire(ctx, s)
	if postCommitErr != nil && dup == nil {
		return nil, postCommitErr
	}
	// Event-driven drive: a →done transition may unblock dependents (the
	// reverse-edge cascade); a requeue re-enters the ready set once its
	// cooldown expires (the sweep observes the expiry).
	if toStage == StageDone {
		s.pokeDrive(p.ID)
	}
	_ = dup // 200-with-original: the reloaded row IS the original outcome
	out, err := s.store.resolveTask(ctx, s.q(), p.ID, t.ID)
	if err != nil {
		return nil, err
	}
	// #1922: the stage-move echo rides the read-edge phrase translation.
	s.translateTaskReads(ctx, out)
	return out, nil
}

func structMap(r moveStageResult) map[string]any {
	m := map[string]any{
		"task_id": r.TaskID, "from_stage": r.FromStage, "requested_to": r.RequestedTo,
		"resulting_stage": r.ResultingStage, "reclaimed": r.Reclaimed,
	}
	if r.ContinuationPending {
		m["continuation_pending"] = true
	}
	if r.postCommitErr != nil {
		m["admission_queued"] = true
	}
	return m
}

// --- The pending_input usability seam (tsk-smooth-myriad-remembers) ---
//
// The 2026-12-16 live diagnosis: a worker's own flag-op (board_move_stage
// toStage=pending_input) froze its routes — the forward writes and the
// verdict refuse on a flagged row, and the exits are manager-grade by
// design — and NONE of the clear paths was discoverable from the frozen
// state without reading this file (multiple turns spent exploring). The
// fix is threefold:
//
//  1. THE RETAINED RESUME PATH (retractionEligible + the retraction
//     arm): the SETTER's own un-freeze route. A worker-set flag
//     (pending_origin='worker') with the live claim token and a
//     same-stage move clears the flag IN PLACE — claim, lease,
//     identity, and attempts untouched, no re-claim mint, the real
//     stage never moves. The setter keeps its resume path; the flag-op
//     can no longer freeze the routes its setter would need to
//     un-freeze. The manager exits (the re-claim / re-queue, the ONE
//     attempts reset) stay manager-only — the human's judgment paths
//     are untouched, and the worker-exit denial holds for them.
//  2. THE EXIT NAMED AT EVERY FROZEN EDGE (pendingInputExitProse + the
//     refusal details below): the read edge carries pendingInputExit on
//     every flagged row (board_read / board_list and every write echo),
//     and every frozen-route refusal names the clear paths — discovery
//     no longer requires the source.
//  3. THE ORIGIN PROVENANCE (pendingFlagOriginForSurface + migration
//     000068): the flag-op stamps WHO set it — the worker surface
//     'worker', every other surface 'manager' — so the retraction stays
//     scoped to the worker's OWN questions (a manager-set park is not
//     the worker's to withdraw). The pre-fix arms stamped 'worker' for
//     every surface, making the setter class unreadable.

// pendingInputExitProse is the read edge's frozen-state exit note (the
// Task.PendingInputExit field content). ONE definition: the read field
// and the refusals name the SAME paths in the SAME words — a frozen
// worker sees one story everywhere it looks.
const pendingInputExitProse = "pending_input is set — the row's routes are frozen until the flag clears. YOUR OWN retraction (worker-set flag, your claim token live): worker-surface board_move_stage back to the row's stage clears the flag in place — claim, lease, attempts untouched, work resumes. THE MANAGER EXITS (any in-workspace session): a claim-token-less board_move_stage (it rides the manager-grade surface) to in_progress (the resume re-claim — fresh claim, attempts reset) or backlog (the re-queue). This note renders in board_read's pendingInputExit field; verdict and done routes unlock once the flag clears."

// decoratePendingInputExit stamps the frozen-state exit note on a
// flagged row (pure, idempotent — every read edge calls it; an unset
// flag clears the field so a stale copy never carries it).
func decoratePendingInputExit(t *Task) {
	if t == nil {
		return
	}
	if t.PendingInput {
		t.PendingInputExit = pendingInputExitProse
	} else {
		t.PendingInputExit = ""
	}
}

// pendingInputFrozenRefusal is the GuardStage detail for a
// non-enumerated move on a flagged row: the frozen state names the
// clear paths instead of a bare "not enumerated" (the evidence's
// discovery hole — the pre-fix refusal named nothing).
func pendingInputFrozenRefusal(from, to string) string {
	return "the row is pending_input-flagged — its routes are frozen except the clear paths (the worker-setter's same-stage retraction; the manager-grade claim-token-less board_move_stage to in_progress or backlog — the read edge's pendingInputExit field names them): " +
		from + "→" + to + " is not enumerated while the flag is set"
}

// pendingInputWorkerExitRefusalDetail — the worker-surface exit denial
// (GuardManagerSurface). The pre-fix text named the manager route
// without naming the targets or the setter's own retraction; a frozen
// worker reading ONLY this refusal could not act on it.
const pendingInputWorkerExitRefusalDetail = "pending_input exits are human or manager decisions (the worker surface is denied): the manager exits are the claim-token-less board_move_stage to in_progress (the resume re-claim) or backlog (the re-queue); YOUR OWN in-place retraction is the worker-surface board_move_stage back to the row's stage while your claim token is still live (worker-set flags only) — board_read's pendingInputExit field names all the paths"

// pendingInputRetractTokenRefusalDetail — the retraction attempted
// without the row's live claim token (the setter's retained capability
// is token-keyed; a stale/foreign token is not the setter).
const pendingInputRetractTokenRefusalDetail = "the pending_input retraction requires the row's live claim token — the setter's retained resume path; re-read the story with board_read (a 409 claim_token means the claim is no longer yours)"

// pendingFlagOriginForSurface stamps the flag-op's origin by SETTER
// CLASS: the worker surface's flag is the worker's own question
// ('worker' — retraction-eligible); every other surface (the REST/UI
// drag, the manager-grade agent surface) is a manager park ('manager' —
// manager exits only). Migration 000068 admits the value.
func pendingFlagOriginForSurface(surface string) string {
	if surface == SurfaceAgent {
		return PendingOriginWorker
	}
	return PendingOriginManager
}

// retractionEligible reports whether THIS actor's move on THIS flagged
// row is the setter's in-place retraction: the worker surface, a
// worker-set flag, and a same-stage target (the flag-op's own stage —
// the real stage never moves). The token requirement rides the park's
// own shape: a CLAIMED park (in_progress) is undone by its live claim
// holder — the token is the setter's retained authority; a REVIEW-stage
// park carries no token (the forward exit cleared the claim before the
// flag rode — the 2026-12-16 incident's own shape: the route to done
// frozen by a flag set from review), so there is nothing to match and
// the worker surface's same-stage move IS the undo. THE AUTHORSHIP
// WALL (the §4.2 boundary at the retraction edge): the retraction is
// the WORKER-AUTHORED flag's undo — the flag-op's bare raise
// (wait_reason NULL) and the worker's own declared wait; a
// coupling-composed reason (the sweep's pending-permission/question
// raise, the composer's stable prefix) is the PLATFORM's wait on the
// worker's session — a delegated worker is not the human the exit
// exists for (#1832 §4.2), and the sweep's own resume arm (the
// composer-prefix clear) is the coupling raise's path back. Everything
// else on a flagged row keeps the enumerated machine's shape.
func retractionEligible(cur *Task, actor Actor, toStage string) bool {
	if !cur.PendingInput || toStage != cur.Stage {
		return false
	}
	if actor.Surface != SurfaceAgent {
		return false
	}
	if cur.PendingOrigin == nil || *cur.PendingOrigin != PendingOriginWorker {
		return false
	}
	if couplingComposedWaitReason(cur) {
		return false
	}
	if cur.ClaimToken != "" && (actor.ClaimToken == "" || actor.ClaimToken != cur.ClaimToken) {
		return false
	}
	return true
}

// couplingComposedWaitReason reports whether the row's wait_reason is
// the pending-coupling's own composed prose — the stable composer
// prefix (pendingWaitReasonPrefix), the #2203 single definition the
// refresh/resume predicates already share. The sweep raises its
// pending-permission/question waits with that prefix and origin
// 'worker' (the question is the worker session's own — the harness
// holds ITS pending ask); the authorship prefix, not the origin, is
// what separates the coupling's raises from the worker-authored flags
// the retraction exists to un-freeze.
func couplingComposedWaitReason(cur *Task) bool {
	return cur.WaitReason != "" && strings.HasPrefix(cur.WaitReason, pendingWaitReasonPrefix)
}

// moveStageTx performs one guarded transition inside tx. The row is
// locked and re-read (server arbitration): a raced write sees the fresh
// stage and fails cleanly. entryPersona is the target stage's resolved
// persona for a persona-bearing ENTRY (→in_review today); non-nil, the
// transition mints the persona claim in the same statement set and the
// returned nudge spawns the persona worker post-commit. verdictBounce
// is true only for RecordVerdict's transition: a fail verdict's
// in_review → in_progress bounce is exempt from the slot gate (the
// 2026-12-29 ruling at the bounce arm below).
// nolint:gocyclo — the stage machine's arbitration is one transactional
// unit: the enumerated-transition table, the token/pause/pending_input
// guards, and the slot gate share the locked row-read; extracting guards
// into helpers would scatter the locking discipline across call sites
// without reducing the decision count (the complexity is the transition
// table's inherent shape). The unit is pinned by the guard-routed test
// suite (stage machine + slot-gate burst pins).
func (s *Service) moveStageTx(ctx context.Context, tx pgx.Tx, actor Actor, taskID, toStage, evidenceURL string, entryPersona *PersonaConfig, verdictBounce bool) (moveStageResult, nudge, error) { //nolint:gocyclo
	cur, err := s.store.taskForUpdate(ctx, tx, taskID)
	if err != nil {
		return moveStageResult{}, nudge{}, err
	}
	from := cur.Stage
	res := moveStageResult{TaskID: taskID, FromStage: from, RequestedTo: toStage}

	// The pending_input (flag) exits are manager-surface-only for WORKERS
	// (a delegated worker is not the human the exit exists for; its token
	// does not unlock self-exit). #1832 WS2: the pod seam's
	// manager-grade agent surface (SurfaceAgentManager — open to ANY
	// in-workspace session since the #1747 §5 manager grant's repeal,
	// ruling 2026-10-27 / tsk-copper-refectory-generates) is a manager
	// surface; the ordinary-worker rule is unchanged. 000050: the flag
	// replaces the stage — the guard keys on the flag, not the stage.
	// THE SETTER'S RETAINED RESUME PATH (tsk-smooth-myriad-remembers):
	// the worker's OWN flag-op must not freeze the routes its setter
	// needs to un-freeze — a worker-set flag (pending_origin='worker')
	// and a same-stage move is the in-place RETRACTION (the arm below),
	// not an exit: it clears the flag with claim, lease, and attempts
	// untouched. The token requirement rides the park's shape: a CLAIMED
	// park (in_progress) demands the live claim token (the setter's
	// retained authority); the REVIEW-stage park carries no token (the
	// forward exit cleared the claim before the flag rode — the
	// incident's own shape) and needs none. Every other worker-surface
	// move on a flagged row stays denied — the refusal NAMES the clear
	// paths (the 2026-12-16 freeze cost multiple discovery turns because
	// nothing did). A token mismatch on the claimed retraction shape is
	// the claim_token class: the retained path is the SETTER's
	// capability.
	if cur.PendingInput && actor.Surface == SurfaceAgent {
		if retractionEligible(cur, actor, toStage) {
			// the retraction — fall through to the machine (THE predicate
			// owns the arbitration — review r0 finding 2: one predicate,
			// no hand-inlined twins to drift: surface + origin + same-stage
			// + the park's own token shape)
		} else if toStage == from && cur.PendingOrigin != nil && *cur.PendingOrigin == PendingOriginWorker &&
			!couplingComposedWaitReason(cur) && cur.ClaimToken != "" {
			// the retraction's shape with the wrong token (a worker-authored
			// flag — the authorship wall excluded): the retained path is the
			// SETTER's capability, token-keyed — the claim_token class, not
			// the surface wall. A coupling-composed reason NEVER lands here:
			// it is not the setter's shape at all (the surface wall below).
			return res, nudge{}, &GuardError{Code: GuardClaimToken, Detail: pendingInputRetractTokenRefusalDetail}
		} else {
			return res, nudge{}, &GuardError{Code: GuardManagerSurface, Detail: pendingInputWorkerExitRefusalDetail}
		}
	}

	// #1747 pause-must-pause: FORWARD stage-writes refuse on a
	// paused task (its worker was halted; the flag gates progress until
	// resume). Backward/review moves and pending_input entry stay legal —
	// pause gates claiming and forward progress, never the question path.
	if toStage == StageInReview || toStage == StageDone {
		if paused, perr := s.effectivePausedTx(ctx, tx, cur); perr != nil {
			return res, nudge{}, perr
		} else if paused {
			return res, nudge{}, &GuardError{Code: GuardPaused, Detail: "the task is paused — forward stage-writes refuse until resume (its worker was halted)"}
		}
	}

	// Enumerated-transition check FIRST (an illegal drag reports its own
	// class regardless of the token), then the claim-token guard for the
	// legal in-flight writes (§4.2): manager surfaces hold no token — an
	// optimistic drag on a claimed row snaps back. 000050: pending_input
	// is a flag-op alias, not a stored stage — a FLAGGED row (real stage
	// in_progress/in_review, flag set) addresses its exits through the
	// alias: fromKey maps the flagged row onto the pending_input column
	// of the table so the two exit pairs match (a stored 'pending_input'
	// from-stage no longer exists to key on), and every OTHER target
	// from a flagged row refuses here exactly as the stage form did (the
	// owner question gates forward progress until resolved). 'failed' is
	// the new failure terminus (nudge self-fail enters it; rearm exits
	// it).
	legal := map[[2]string]bool{
		{StageInProgress, StageInReview}:     true,
		{StageInProgress, StageDone}:         true,
		{StageInProgress, StageFailed}:       true,
		{StageInReview, StageInProgress}:     true,
		{StageInReview, StageDone}:           true,
		{StageInReview, StageFailed}:         true,
		{StageInProgress, StagePendingInput}: true, // flag set
		{StageInReview, StagePendingInput}:   true, // flag set
		{StagePendingInput, StageBacklog}:    true, // flag clear → re-queue
		{StagePendingInput, StageInProgress}: true, // flag clear → re-claim
	}
	fromKey := from
	if cur.PendingInput {
		fromKey = StagePendingInput // the flag rides the real stage; exits address the alias
	}
	// The setter's retraction pair (tsk-smooth-myriad-remembers): a
	// same-stage move on a flagged row is the in-place flag undo — legal
	// beyond the static table (the flag-op's own stage was never a
	// target; the retraction addresses it). Eligibility (surface / token
	// / origin) was already arbitrated in the policy block above — an
	// ineligible caller never reaches this line on the pair. The SAME
	// predicate owns both arbitrations (review r0 finding 2).
	retractionPair := retractionEligible(cur, actor, toStage)
	if !legal[[2]string{fromKey, toStage}] && !retractionPair {
		if cur.PendingInput {
			// 000050 + the usability fix: a frozen row's refusal NAMES the
			// clear paths — never a bare "not enumerated" (the evidence's
			// discovery hole).
			return res, nudge{}, &GuardError{Code: GuardStage, Detail: pendingInputFrozenRefusal(from, toStage)}
		}
		return res, nudge{}, &GuardError{Code: GuardStage, Detail: "stage transition " + from + "→" + toStage + " is not enumerated in the machine"}
	}
	// 000050 parity on the token guard: the old flag-exit writes moved
	// FROM the pending_input stage, which the guard never covered — a
	// flagged row keeps its real stage (in_progress) AND its token, so
	// the guard would newly refuse the human exit it always allowed.
	// Skip the guard on the EXIT side only (flagged rows); entry and
	// every other in_progress write keep it.
	if from == StageInProgress && !cur.PendingInput && actor.ClaimToken != cur.ClaimToken {
		return res, nudge{}, &GuardError{Code: GuardClaimToken, Detail: "stage writes on a claimed task require its live claim token"}
	}

	var resulting string
	var reclaimed bool
	var postNudge nudge
	switch {
	case from == StageInProgress && toStage == StageInReview:
		// Forward exit: work done, awaiting review — nothing is leased.
		// The identity is retained (the RC2 drift consumer; §4.1 — the
		// BOUNCE no longer reads it, see the capture note below).
		// #1813: a completed turn is SUCCESS — the failure overlay and
		// its consecutive count reset here.
		//
		// #1959: the forward exit also CAPTURES the bounce-consumer
		// identity — implementer_session=assignee_session (the SET
		// reads the pre-update column: the worker that did the work and
		// moved the row here). assignee_session itself keeps its
		// live-claim lifecycle (the reviewer persona's spawn-stamp
		// overwrites it, the #1947 lapse pass clears it); the bounce no
		// longer reads it — see the bounce arm below.
		//
		// Stage-persona claim-then-spawn: with a persona configured for
		// in_review the ENTRY mints the persona claim (fresh token +
		// lease for the reviewer-class worker — one lease, one token,
		// the same guarded spawn-stamp as every claim) in the SAME
		// transaction, and the nudge spawns post-commit. No persona:
		// today's shape exactly (token+lease cleared, nothing spawned).
		if entryPersona != nil {
			// Same forward-exit statement as the no-persona shape (the
			// implementer's token+lease end here; identity retained),
			// then the persona mint layers the reviewer-class claim on
			// top — one transaction, claim-before-spawn.
			resulting, err = s.updateStageTx(ctx, tx, taskID, from, toStage,
				`claim_token=NULL, claim_admission=NULL, admission_queued_at=NULL, lease_expires_at=NULL, claim_incremented_attempts=false, claim_persona=NULL,
				 implementer_session=assignee_session`+reset_overlay, evidenceURL, actor)
			if err == nil {
				var token string
				token, err = s.personaClaimMintTx(ctx, tx, taskID, StageInReview, entryPersona.Label())
				// #2265 M3: token "" (nil error) is the memory guard's
				// deferred mint — the row sits in_review UNCLAIMED (today's
				// no-persona shape, byte-identical); the reconciler's
				// unclaimed-in_review re-claim pass mints when admission
				// clears. No event, no spawn nudge.
				if err == nil && token != "" {
					var evt Event
					evt, err = personaClaimEventTx(ctx, tx, cur.ProjectID, taskID, StageInReview, entryPersona, "engine", cur.Attempts)
					if err == nil {
						// The mint's event rides the nudge for post-commit
						// SSE publication (§4.6 persist-then-publish).
						postNudge = nudge{taskID: taskID, token: token, spawn: true, events: []Event{evt}}
					}
				}
			}
		} else {
			resulting, err = s.updateStageTx(ctx, tx, taskID, from, toStage,
				`claim_token=NULL, claim_admission=NULL, admission_queued_at=NULL, lease_expires_at=NULL, claim_incremented_attempts=false, claim_persona=NULL,
				 implementer_session=assignee_session`+reset_overlay, evidenceURL, actor)
		}

	case from == StageInProgress && toStage == StageDone:
		if err := s.doneGuard(cur, evidenceURL); err != nil {
			return res, nudge{}, err
		}
		resulting, err = s.updateStageTx(ctx, tx, taskID, from, toStage,
			`claim_token=NULL, claim_admission=NULL, admission_queued_at=NULL, lease_expires_at=NULL, claim_incremented_attempts=false, claim_persona=NULL`+reset_overlay, evidenceURL, actor)
		if err == nil {
			// M1 (#2265): the terminal write ends this claim — the row's
			// session identities become archive candidates (census at
			// fire time keeps a multi-story session alive until its LAST
			// story closes).
			s.collectArchiveCandidates(&postNudge, cur, ArchiveReasonDone)
			err = s.doneCascade(ctx, tx, cur, evidenceURL, &postNudge)
		}

	case from == StageInProgress && toStage == StagePendingInput:
		// FLAG SET from live work (000050: pending_input is a flag, not a
		// stage — the row keeps in_progress, the clock suspended by the
		// RC1 scan's flag exclusion). Token + identity retained. Typed
		// dress: every flag-set stamps wait_on='user' (migration 000060)
		// and clears any prior wait_reason (an event-wait converting to
		// the flag leaves its prose behind — the flag's reason is the
		// next declaration's to state). The ORIGIN stamps the SETTER CLASS
		// (tsk-smooth-myriad-remembers): 'worker' for the worker surface
		// (its own question — the in-place retraction stays its exit),
		// 'manager' for every other surface (the manager's park keeps its
		// manager-only exits; migration 000068 admits the value).
		flagOrigin := pendingFlagOriginForSurface(actor.Surface)
		// THE PER-EPISODE RAISE EPOCH (review r0 finding 1): the
		// retraction made flag→retract→re-flag a same-attempts worker
		// cycle — the attempts-keyed deterministic event id replayed the
		// first raise's, recordEventTx's ON CONFLICT DO NOTHING dropped
		// the second question, and the subscribed question wake silently
		// never minted. The epoch (incremented at EVERY raise, never
		// reset — migration 000069) is the per-episode uniqueness
		// dimension: no raise's question is ever swallowed.
		var flagEpoch int
		err := tx.QueryRow(ctx, `
			UPDATE tasks SET pending_input=true, pending_origin=$3, wait_on='user', wait_reason=NULL,
				pending_flag_epoch=pending_flag_epoch+1, updated_at=now()
			WHERE id=$1 AND stage=$2 AND NOT pending_input
			RETURNING pending_flag_epoch`, taskID, from, flagOrigin).Scan(&flagEpoch)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return res, nudge{}, &GuardError{Code: GuardStage, Detail: "the row moved or was already flagged — server-arbitrated refusal"}
			}
			return res, nudge{}, err
		}
		// The committed question rides post-commit publication (§4.6): a
		// discarded recordEventTx result commits a row the event plane
		// never sees — the matcher never hears the flag, the subscribed
		// question wake never mints (the e2e pin's first CI exposure). A
		// replayed id (no row, no view) publishes nothing. The payload's
		// origin is the SETTER class (see the arm's head comment).
		flagEvt, err := recordEventTx(ctx, tx, cur.ProjectID, engineEventID("flag", taskID, cur.Attempts)+":"+itoa(flagEpoch), "pending_input_flag",
			"task", taskID, actor, map[string]any{"task_id": taskID, "flag": true, "origin": flagOrigin})
		if err != nil {
			return res, nudge{}, err
		}
		postNudge.events = append(postNudge.events, flagEvt)
		resulting = from // the stage is unchanged; the flag rides it

	case from == StageInReview && toStage == StageInProgress && !cur.PendingInput:
		// The bounce (#1959): re-claim for the ORIGINAL IMPLEMENTER —
		// fresh token + lease minted in the same statement, flag=false
		// (its 429 never decrements), attempts unchanged, and
		// assignee_session stamped with the implementer IN the mint
		// (never a token-less in_progress row — the identity is known,
		// not awaited from an async stamp). The re-dispatch turn is
		// delivered to the implementer's EXISTING session post-commit
		// (nudge.redispatch); a gone/unresponsive original (never-turned,
		// delivery failure, or no captured identity) falls back to a
		// fresh-implementer spawn. The pre-#1959 guard — refuse on
		// assignee_session == "" — read the LIVE-CLAIM identity, which
		// the reviewer lifecycle empties for the whole mint→stamp window
		// (the live refusals: prompt reviewers verdict before their own
		// async stamp lands); it is gone: the bounce's identity input is
		// implementer_session (captured at the forward exit, preserved
		// through the review lifecycle). A paused row still refuses the
		// MINT (#1747: no re-entry while paused).
		//
		// #2265 M1 (§3.6): the bounce ends the REVIEWER's claim — its
		// session (the row's assignee at bounce time, when distinct from
		// the implementer the mint just re-stamped) is an archive
		// candidate; the implementer's fresh bounce claim keeps the
		// implementer census-alive (and in the legacy no-persona shape —
		// assignee IS the implementer — the distinction collapses and
		// the census simply answers "live": nothing archives).
		if cur.Paused {
			return res, nudge{}, &GuardError{Code: GuardPaused, Detail: "the task is paused — the bounce re-claim refuses until resume"}
		}
		if s.flatAdmission(ctx) {
			// design 0082 §4.2 (flat): the bounce is M4 — a continuation
			// under the per-level bounds, or a gated admission without
			// credit / for a dead implementer. A verdict whose bounce a
			// gate holds still commits: the reviewer's claim ends (no
			// strike) and the row is held continuation_pending for the
			// drive to land.
			var origImp string
			resulting, postNudge, origImp, err = s.bounceFlatTx(ctx, tx, actor, cur, verdictBounce)
			if err == nil && cur.AssigneeSession != "" && cur.AssigneeSession != origImp {
				s.collectArchiveCandidate(&postNudge, cur.ID, cur.ShortID, cur.ProjectID, cur.AssigneeSession, cur.Attempts, ArchiveReasonBounce)
			}
			if err == nil && resulting == StageInReview {
				res.ContinuationPending = true
			}
			break
		}
		// SLOT GATE (slots.go) — RULING 2026-12-29 (tsk-salted-hurdle-covers):
		// a reviewer's FAIL-VERDICT bounce is the CONTINUATION of an
		// already-admitted story, not a new admission, and is EXEMPT from
		// the slot gate. The story held a slot through in_progress; the
		// reviewer claim converts into the implementer's claim (fleet-
		// neutral: the reviewer was already a fleet member). The overshoot
		// is bounded by the in_review rows (at most one per story), normal
		// dispatch stays gated (it counts the bounce claims), so the
		// project drains back under worker_slots as stories complete.
		// The pre-ruling gate refused the bounce with GuardBackpressure
		// as a 200 applied=false outcome; nothing held the idle reviewer's
		// claim while it "waited for a slot", the stale-lease reaper took
		// it with a strike, and a fresh reviewer re-failed the story up to
		// the attempts cap (tsk-dual-snorkel-covers: 4 reaps in 23 min).
		//
		// The MANAGER-surface in_review → in_progress move (MoveStage: a
		// drag or a token-less board_move_stage) STAYS gated: it is a
		// synchronous 409 to a live caller that retries on its own, no
		// reviewer claim waits on it to be reaped, and keeping the
		// exemption on the verdict channel alone keeps every overshoot
		// claim attributable to an applied fail verdict (the board_health
		// slot panel's verdict_bounces column keys on exactly that).
		if !verdictBounce {
			blocked, gateWS, gerr := s.storyClaimGateTx(ctx, tx, cur.ProjectID)
			if gerr != nil {
				return res, nudge{}, gerr
			}
			if blocked {
				slog.WarnContext(ctx, "board: manager bounce re-claim refused — slot gate (the row stays in_review; retry when a slot frees)",
					"task_id", taskID, "project_id", cur.ProjectID, "workspace_id", gateWS)
				return res, nudge{}, &GuardError{Code: GuardBackpressure, Detail: "the project is at its worker_slots — the manager bounce re-claim refuses until a story completes and frees a slot (the row stays in_review; retry when a claim completes, or record a fail verdict — the verdict bounce is slot-gate exempt)"}
			}
		}
		// The dead-implementer fallback (the review-lane lease-hold
		// ruling): a re-claim minted for a PROVABLY dead implementer is a
		// workerless claim — its lease lapses through the full ladder and
		// the row wedge-terminalizes on a timer (the 2026-12-14 finding's
		// exact production shape). A gone target falls back to the fresh
		// spawn arm: a born-alive worker serves the re-claim.
		imp := bounceImplementer(cur)
		origImp := imp
		if imp != "" {
			var bws string
			if serr := tx.QueryRow(ctx, `SELECT COALESCE(target_workspace_id::text,'') FROM projects WHERE id=$1`, cur.ProjectID).Scan(&bws); serr == nil && s.bounceImplementerGone(ctx, txQ{tx}, bws, imp) {
				slog.WarnContext(ctx, "board: bounce implementer is provably dead — the re-claim falls back to a fresh worker spawn (never a workerless claim on a timer)",
					"task_id", taskID, "implementer", imp)
				imp = ""
			}
		}
		resulting, postNudge, err = s.bounceTx(ctx, tx, taskID, imp, actor)
		if err == nil && cur.AssigneeSession != "" && cur.AssigneeSession != origImp {
			s.collectArchiveCandidate(&postNudge, cur.ID, cur.ShortID, cur.ProjectID, cur.AssigneeSession, cur.Attempts, ArchiveReasonBounce)
		}

	case from == StageInReview && toStage == StageDone:
		if err := s.doneGuard(cur, evidenceURL); err != nil {
			return res, nudge{}, err
		}
		resulting, err = s.updateStageTx(ctx, tx, taskID, from, toStage,
			`claim_token=NULL, claim_admission=NULL, admission_queued_at=NULL, lease_expires_at=NULL, claim_incremented_attempts=false, claim_persona=NULL`+reset_overlay, evidenceURL, actor)
		if err == nil {
			// M1: the review ENDED and the work ended — both sessions
			// (the reviewer's assignee stamp + the captured implementer)
			// are candidates (§3.2's in_review→done row).
			s.collectArchiveCandidates(&postNudge, cur, ArchiveReasonDone)
			err = s.doneCascade(ctx, tx, cur, evidenceURL, &postNudge)
		}

	case from == StageInReview && toStage == StagePendingInput:
		// FLAG SET from review (000050: flag-not-stage; row stays in_review).
		// Typed dress: wait_on='user' (migration 000060). The origin
		// stamps the SETTER CLASS — same rule as the in_progress arm
		// above (the reviewer-persona surface is worker-class; a
		// manager/REST set stamps 'manager').
		flagOrigin := pendingFlagOriginForSurface(actor.Surface)
		// THE PER-EPISODE RAISE EPOCH, same as the in_progress arm above
		// (review r0 finding 1 — migration 000069): the raise's epoch is
		// the event id's per-episode uniqueness dimension.
		var flagEpoch int
		err := tx.QueryRow(ctx, `
			UPDATE tasks SET pending_input=true, pending_origin=$3, wait_on='user', wait_reason=NULL,
				pending_flag_epoch=pending_flag_epoch+1, updated_at=now()
			WHERE id=$1 AND stage=$2 AND NOT pending_input
			RETURNING pending_flag_epoch`, taskID, from, flagOrigin).Scan(&flagEpoch)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return res, nudge{}, &GuardError{Code: GuardStage, Detail: "the row moved or was already flagged — server-arbitrated refusal"}
			}
			return res, nudge{}, err
		}
		// The question rides post-commit publication, same as the
		// in_progress arm above (§4.6; the discarded result was the
		// wake's silent hole). The payload's origin is the SETTER class.
		flagEvt, err := recordEventTx(ctx, tx, cur.ProjectID, engineEventID("flag", taskID, cur.Attempts)+":"+itoa(flagEpoch), "pending_input_flag",
			"task", taskID, actor, map[string]any{"task_id": taskID, "flag": true, "origin": flagOrigin})
		if err != nil {
			return res, nudge{}, err
		}
		postNudge.events = append(postNudge.events, flagEvt)
		resulting = from

	case retractionEligible(cur, actor, toStage):
		// THE SETTER'S RETRACTION (tsk-smooth-myriad-remembers): the
		// worker-set flag's in-place clear — the resume path the flag-op
		// retains for its setter. THE predicate owns the case shape
		// (review r0 finding 2); eligibility was arbitrated in the
		// policy block (surface + origin + the LIVE claim token); this
		// arm is the write: the flag, its origin, and the typed-wait
		// dress clear; the claim (token, lease, identity), the attempts
		// ledger, and the real stage are untouched — no re-claim mint,
		// no attempts reset, no transition row (the stage never moves).
		// The event audits the undo (flag=false, retracted=true) —
		// distinct from the exits' flagclear.
		// The suspended clock resumes, never consumed: the park kept the
		// claim's lease untouched while the RC1 scan excluded the flagged
		// row — a long park would otherwise resume with a lapsed lease and
		// the ladder would re-park the freshly un-frozen row within one
		// sweep. The retraction call is the liveness proof: the CLAIMED
		// park re-arms the lease and stamps progress; the REVIEW-stage
		// park has no lease (the forward exit ended it) and keeps that
		// shape. The stale nudge sentinel clears with the park (the
		// manager exits clear it too — a stale sentinel on an unflagged
		// row is the pre-#2203 wedge shape). The WHERE carries the ROW's
		// claim token (NULL for the review park) — the authority was
		// arbitrated in the policy block; the predicate is the
		// server-arbitration against a raced row.
		if s.flatAdmission(ctx) && cur.ClaimToken != "" && from == StageInProgress {
			// design 0082 §4.2 (flat): the retraction re-occupies the seat
			// its park released — M8, a re-admission through the count
			// caps only. Denied ⇒ the row is QUEUED (still parked, token
			// and session kept), the in-flight turn is aborted, and the
			// worker is told — non-retryably — to end its turn; the drive
			// regrants it ahead of the backlog and delivers RESUME.
			queued, qerr := s.retractOrQueueTx(ctx, tx, cur, &postNudge, &res)
			if qerr != nil {
				return res, nudge{}, qerr
			}
			if queued {
				resulting = from
				break
			}
		}
		var parkToken *string
		if cur.ClaimToken != "" {
			parkToken = &cur.ClaimToken
		}
		var parkEpoch int
		err := tx.QueryRow(ctx, `
			UPDATE tasks SET pending_input=false, pending_origin=NULL, wait_on=NULL, wait_reason=NULL,
				nudge_id=NULL, nudged_at=NULL, updated_at=now(),
				claim_admission=CASE WHEN claim_token IS NOT NULL THEN 'admitted' ELSE claim_admission END, admission_queued_at=NULL,
				lease_expires_at=CASE WHEN claim_token IS NOT NULL THEN now()+make_interval(secs=>$4::float8) ELSE lease_expires_at END,
				last_progress_at=CASE WHEN claim_token IS NOT NULL THEN now() ELSE last_progress_at END
			WHERE id=$1 AND stage=$2 AND pending_input AND claim_token IS NOT DISTINCT FROM $3
			RETURNING pending_flag_epoch`,
			taskID, from, parkToken, s.cfg.LeaseDuration.Seconds()).Scan(&parkEpoch)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return res, nudge{}, &GuardError{Code: GuardStage, Detail: "the row moved or was already unflagged — server-arbitrated refusal"}
			}
			return res, nudge{}, err
		}
		if _, err := recordEventTx(ctx, tx, cur.ProjectID, engineEventID("flagretract", taskID, cur.Attempts)+":"+itoa(parkEpoch), "pending_input_flag",
			"task", taskID, actor, map[string]any{"task_id": taskID, "flag": false, "retracted": true, "origin": PendingOriginWorker}); err != nil {
			return res, nudge{}, err
		}
		resulting = from // the stage is unchanged; only the flag lifted

	case cur.PendingInput && (toStage == StageBacklog || toStage == StageInProgress):
		// FLAG CLEAR — the human exit (000050: the row's REAL stage was
		// never left; the exit clears the flag and takes the enumerated
		// end state). The ONE write that resets attempts (a human
		// re-queue is a fresh judgment). Identity present → re-claim
		// branch (fresh token+lease, nudge); none → backlog branch (the
		// dead worker is never re-nudged). The branch keys on identity
		// presence, never token presence. The re-claim MINT refuses on a
		// paused row (#1747: no re-entry while paused — resume first);
		// the backlog exit stays open (parking is exactly what a paused
		// row wants).
		if toStage == StageInProgress && cur.Paused {
			return res, nudge{}, &GuardError{Code: GuardPaused, Detail: "the task is paused — the re-claim exit refuses until resume (backlog remains open)"}
		}
		// #2265 M3: the re-claim exit is a mint site — a workspace below
		// the spawn-admission floor defers it to the BACKLOG branch (the
		// honest degrade: the flag still clears and the row parks
		// ready; the drive mints a fresh claim when admission clears —
		// never a re-claim minted into exhaustion, and the deferral is
		// logged, never silent).
		reclaimDeferred := false
		var admitN nudge // the flat admission's inline eviction (carried onto postNudge)
		if toStage == StageInProgress && cur.AssigneeSession != "" {
			reclaimDeferred = s.admissionDeferredForProject(ctx, tx, cur.ProjectID, cur.ID)
			if !reclaimDeferred {
				// SLOT GATE (slots.go): the resume re-claim is a story-claim
				// mint. Blocked ⇒ the BACKLOG branch — the honest degrade the
				// admission deferral already owns: the flag still clears (the
				// human exit lands), the row parks ready, and the drive
				// re-claims when a slot frees. Never a mint over a full
				// project; the decision is logged, never silent.
				if s.flatAdmission(ctx) {
					// design 0082 (flat): M3 is a re-admission through
					// every count cap — now including the owner level — and
					// the physical gates; a full fleet evicts inline.
					ok, aerr := s.pendingExitAdmitTx(ctx, tx, cur, &admitN)
					if aerr != nil {
						return res, nudge{}, aerr
					}
					reclaimDeferred = !ok
				} else {
					blocked, gateWS, gerr := s.storyClaimGateTx(ctx, tx, cur.ProjectID)
					if gerr != nil {
						return res, nudge{}, gerr
					}
					if blocked {
						slog.WarnContext(ctx, "board: pending resume re-claim deferred — slot gate (the row parks ready; the drive re-claims when a slot frees)",
							"task_id", cur.ID, "project_id", cur.ProjectID, "workspace_id", gateWS)
						reclaimDeferred = true
					}
				}
			}
		}
		if toStage == StageInProgress && cur.AssigneeSession != "" && !reclaimDeferred {
			resulting, reclaimed, postNudge, err = s.exitPendingReclaim(ctx, tx, actor, cur)
			postNudge.events = append(admitN.events, postNudge.events...)
			postNudge.evicted = append(postNudge.evicted, admitN.evicted...)
		} else {
			// §7: a wrap-up row un-parked to backlog ABORTS the wrap-up
			// cycle — the epic's in-flight pointer clears in the same
			// transaction (both rearm exits converge: the pointer either
			// survives to the reconciler's re-claim or clears to a fresh
			// mint at the next drain).
			if cur.Kind == TaskKindWrapup {
				if _, err := clearWrapUpPointerTx(ctx, tx, cur.ProjectID, cur.ID, actor,
					"wrapup:ptr_cleared:"+cur.ID, "wrapup_pointer_cleared"); err != nil {
					return res, nudge{}, err
				}
			}
			resulting, err = s.updateStageTx(ctx, tx, taskID, from, StageBacklog,
				`claim_token=NULL, claim_admission=NULL, admission_queued_at=NULL, lease_expires_at=NULL, assignee_session=NULL, implementer_session=NULL, claim_persona=NULL,
				 claim_incremented_attempts=false, attempts=0, failure_count=0, last_attempt_failed=false, last_failure_at=NULL`, evidenceURL, actor)
		}

	case (from == StageInProgress || from == StageInReview) && toStage == StageFailed:
		// The nudge self-fail (000050): a worker that cannot complete
		// declares failure per the lease-nudge prose. Counts as the
		// attempt's failure; rearm is the exit. Token+identity cleared.
		// Typed wait clears with the terminal (migration 000060: no
		// waiting badge on a failed row).
		//
		// #2265 M1: terminal for the attempt EPISODE — the candidates
		// are captured from the PRE-UPDATE row (the arm's UPDATE clears
		// the identity columns; the row lock read survives it) so the
		// worker's session (and a captured implementer) drains on rearm's
		// fresh episode.
		s.collectArchiveCandidates(&postNudge, cur, ArchiveReasonFailed)
		tag, err := tx.Exec(ctx, `
			UPDATE tasks SET stage='failed', stage_entered_at=now(), pending_input=false, pending_origin=NULL,
				wait_on=NULL, wait_reason=NULL,
				nudge_id=NULL, nudged_at=NULL,
				claim_token=NULL, claim_admission=NULL, admission_queued_at=NULL, lease_expires_at=NULL, assignee_session=NULL, implementer_session=NULL,
				claim_incremented_attempts=false, claim_persona=NULL,
				last_attempt_failed=true, failure_count=failure_count+1, last_failure_at=now()
			WHERE id=$1 AND stage=$2`, taskID, from)
		if err != nil {
			return res, nudge{}, err
		}
		if tag.RowsAffected() == 0 {
			return res, nudge{}, &GuardError{Code: GuardStage, Detail: "the row moved — server-arbitrated refusal"}
		}
		if err := writeTransition(ctx, txQ{tx}, taskID, from, StageFailed, evidenceURL, actor); err != nil {
			return res, nudge{}, err
		}
		resulting = StageFailed

	default:
		return res, nudge{}, &GuardError{Code: GuardStage, Detail: "stage transition " + from + "→" + toStage + " is not enumerated in the machine"}
	}
	if err != nil {
		return res, nudge{}, err
	}
	res.ResultingStage = resulting
	res.Reclaimed = reclaimed
	return res, postNudge, nil
}

// nudge is the deferred post-commit side-effect carrier (r1-C5: a
// rollback must never emit one). Under the merged design's re-spawn
// semantics the delivery is a SPAWN of the fresh worker that receives
// the token in its charter (optionally aborting a superseded live
// session first — the interrupt seam); there are no nudges to dead
// sessions anywhere. #1959 adds the re-dispatch arm: the bounce's
// fresh claim delivered to the ORIGINAL implementer's EXISTING session
// (redispatch target) — the ruling's bounce-target semantics; the
// fresh-spawn arm remains the fallback for a gone/unresponsive
// original. events carries nested settle events (the #1832
// review-complete/park coupling) for post-commit SSE publication;
// pokeProjects carries settle-touched projects for the dispatch drive
// (a settled review may live in a SIBLING project of the subject —
// review r1, finding 5: unblocked dependents there get the event-driven
// drive, not just the sweep's latency).
type nudge struct {
	taskID, token string
	spawn         bool
	abortAssignee string
	redispatch    string // #1959: existing-session re-dispatch target (the ORIGINAL implementer)
	events        []Event
	pokeProjects  []string
	deposed       []deposedWorker // S8: claimants deposed by in-transaction writes (the done-settle's anchored reviews) — aborted post-commit
	// archives is the M1 arm (#2265, design 0076 §3.1): sessions to
	// archive AFTER the terminal commit — candidates captured at the
	// write from the pre-update row, census-guarded at fire time. The
	// archive rides THIS carrier because it is exactly the r1-C5 class
	// of side effect: it must observe the durable terminal state,
	// never a rolled-back one.
	archives []sessionArchive
	// evicted carries an inline fleet eviction (design 0082 §4.4.4: M3/M8
	// at a full fleet) to its post-commit counter, WARN and archive.
	evicted []quotaEviction
	// abortOnly aborts the assignee's in-flight turn post-commit without a
	// spawn (the M8 denial: the row is queued, its session kept).
	abortOnly string
}

func (n nudge) fire(ctx context.Context, s *Service) {
	for _, evt := range n.events {
		s.publishCommitted(evt)
	}
	for _, v := range n.evicted {
		s.afterEviction(ctx, v)
	}
	if n.abortOnly != "" && s.aborter != nil {
		_ = s.aborter(ctx, n.taskID, n.abortOnly)
	}
	for _, pid := range n.pokeProjects {
		s.pokeDrive(pid)
	}
	// S8: the settle's deposed reviewers first (post-commit — the
	// claims are durably ended), then the spawn arms.
	s.abortDeposedWorkers(ctx, n.deposed)
	// M1 (#2265): the terminal archive batch — AFTER the settle's own
	// deliveries (a session being aborted must not also be mid-
	// delivery), BEFORE the spawn arms (§3.3's ordering). Census-guarded
	// at fire time; best-effort at every layer; the RC6 sweep converges
	// whatever this pass misses.
	s.archiveSessions(ctx, n.archives)
	if n.redispatch != "" {
		s.redispatchBounce(ctx, n.taskID, n.token, n.redispatch)
		return
	}
	if !n.spawn {
		return
	}
	if n.abortAssignee != "" && s.aborter != nil {
		_ = s.aborter(ctx, n.taskID, n.abortAssignee)
	}
	s.spawnFor(ctx, n.taskID, n.token)
}

// redispatchBounce delivers the #1959 bounce re-dispatch turn to the
// ORIGINAL implementer's existing session: the fresh bounce claim
// token + the embedded verdict chain (findings as iteration history).
// Fallback to a fresh-implementer spawn (the merged design's re-spawn
// semantics) fires ONLY when the original is gone/unresponsive: no
// delivery seam installed (the inert-engine shape), zero turn evidence
// (never-turned), or a delivery error (archived/reaped — the seam's
// own liveness answer).
//
// #1959c: the stored implementer identity is resolved to the RAW
// harness id BEFORE either consumer runs — the turn-evidence consult
// and the delivery seam are both raw-keyed (session_index.session_id;
// opencode's routes), and the row may hold the platform PHRASE (the
// durable identity, #1850/#1816 — the form the live 0.44.3 probe
// indicted). Unresolved upstream of the pre-check, a phrase reads
// "never indexed = never turned" at the evidence arm and the bounce
// falls back to a fresh spawn WITHOUT the delivery seam ever running —
// the ordering defect review F1 pinned (PR #1967 r1). Resolution is
// best-effort by the read edge's degraded posture (resolveImplementerRef):
// a phrase no live session holds keeps the stored ref, and the evidence
// consult's honest zero drives the fallback (a dead original's verdict).
func (s *Service) redispatchBounce(ctx context.Context, taskID, token, implementer string) {
	if s.redispatcher == nil {
		s.spawnFor(ctx, taskID, token) // no delivery seam: the fresh-worker fallback
		return
	}
	// #1959c: resolve the stored identity BEFORE the evidence consult —
	// see the function header (both raw-keyed consumers receive the raw
	// id; unresolved phrases degrade honestly).
	implementer = s.resolveImplementerRef(ctx, taskID, implementer)
	if s.turnEvidence != nil {
		if turns, err := s.turnEvidence.SessionTurnEvidence(ctx, implementer); err == nil && turns <= 0 {
			slog.WarnContext(ctx, "board: bounce re-dispatch skipped — original implementer never turned; falling back to a fresh worker",
				"task_id", taskID, "implementer", implementer)
			s.spawnFor(ctx, taskID, token)
			return
		}
	}
	t := s.mustTask(ctx, taskID)
	if t == nil {
		return
	}
	// The model pre-step (design 0077 §5.2): the story's resolved model
	// applies to the ORIGINAL implementer's session BEFORE the re-entry
	// turn (the R4 claim amendment). A failure falls back to the
	// fresh-worker spawn — the same fallback a dead delivery takes (the
	// story's model is the contract; a silent mismatch is what the
	// amendment kills). nil seam / nil ref = no-op (the inert-engine
	// shape; no model level in the chain; the §6 stale fallback — the
	// workspace default applies and the session keeps its model).
	if s.modelSwitcher != nil {
		workspaceID := ""
		if p := s.projectFor(ctx, t.ProjectID); p != nil {
			workspaceID = p.TargetWorkspaceID
		}
		if err := s.modelSwitcher(ctx, workspaceID, implementer, t.ShortID); err != nil {
			slog.WarnContext(ctx, "board: bounce re-dispatch model switch failed — falling back to a fresh worker",
				"task_id", taskID, "implementer", implementer, "err", err.Error())
			s.spawnFor(ctx, taskID, token)
			return
		}
	}
	text := bounceRedispatchText(t, token, s.claimVerdictChain(ctx, t.ProjectID, taskID))
	if err := s.redispatcher(ctx, implementer, text, t.ShortID); err != nil {
		slog.WarnContext(ctx, "board: bounce re-dispatch delivery failed — falling back to a fresh worker",
			"task_id", taskID, "implementer", implementer, "err", err.Error())
		s.spawnFor(ctx, taskID, token)
	}
}

// bounceRedispatchText renders the re-dispatch turn's message: the
// fresh bounce claim token (the prior token died with the verdict),
// the task addressing, and the embedded verdict chain — the same
// iteration-history block the fresh-spawn charter carries
// (RenderVerdictChain), so the original worker sees byte-equivalent
// findings whether it is re-dispatched or replaced.
func bounceRedispatchText(t *Task, token string, verdicts []Verdict) string {
	var b strings.Builder
	fmt.Fprintf(&b, "BOARD BOUNCE RE-DISPATCH: your task %s failed review (verdict: fail) and was bounced back to in_progress.\n", t.ShortID)
	fmt.Fprintf(&b, "You are the ORIGINAL implementer — you hold the work's context. Address every outstanding finding below,\n")
	fmt.Fprintf(&b, "then move the task back to in_review with evidence.\n\n")
	fmt.Fprintf(&b, "Your FRESH claim token: %s (your prior token is void; this token authorizes your in-flight writes for this task only).\n\n", token)
	if len(t.AcceptanceCriteria) > 0 {
		b.WriteString("Acceptance criteria (all must be met before done, with evidence):\n")
		for _, crit := range t.AcceptanceCriteria {
			mark := " "
			if crit.Met {
				mark = "x"
			}
			fmt.Fprintf(&b, "  [%s] %s\n", mark, crit.Text)
		}
		b.WriteString("\n")
	}
	b.WriteString(RenderVerdictChain(verdicts))
	return b.String()
}

// doneGuard: Done = ALL acceptance criteria met + evidence (ruling R2).
func (s *Service) doneGuard(t *Task, evidenceURL string) error {
	if !criteriaAllMet(t) {
		return &GuardError{Code: GuardDone, Detail: "all acceptance criteria must be met before done (ruling R2)"}
	}
	if evidenceURL == "" {
		return &GuardError{Code: GuardDone, Detail: "done requires evidence_url on the transition (ruling R2)"}
	}
	return nil
}

// doneCascade: the reverse-edge unblock + the wrap-up-aware completion
// seam + the #1832 review settle (the subject's anchored review tasks
// complete or park with the transition), all in the →done transaction.
// The settle's nested events (and a minted wrap-up's spawn, when the
// drain minted one) ride the post-commit nudge for publication.
func (s *Service) doneCascade(ctx context.Context, tx pgx.Tx, t *Task, evidenceURL string, n *nudge) error {
	if _, err := unblockDependents(ctx, txQ{tx}, t.ID, true); err != nil {
		return err
	}
	if _, _, err := s.wrapUpAwareEpicCompletion(ctx, tx, t.EpicID, n); err != nil {
		return err
	}
	settle := &settleOut{}
	if err := s.completeReviewTasks(ctx, tx, t, evidenceURL, nil, n, settle); err != nil {
		return err
	}
	n.events = append(n.events, settle.events...)
	n.pokeProjects = append(n.pokeProjects, settle.pokes...)
	n.deposed = append(n.deposed, settle.deposed...)
	return nil
}

// updateStageTx applies one transition's column updates + the transition
// row. extra is spliced verbatim into SET. 000050: every STAGE
// transition clears the flag + nudge state (the flag ops above never
// route through here — a stage move off a flagged row resolves the
// flag with the move).
func (s *Service) updateStageTx(ctx context.Context, tx pgx.Tx, taskID, from, toStage, extra, evidenceURL string, actor Actor) (string, error) {
	// Typed wait: every STAGE transition is a worker-anchored advance
	// (or the human exit) — the wait clears with the move (migration
	// 000060's "any worker-anchored advance clears it"; the flag ops
	// above never route through here).
	extra += `, pending_origin=NULL, pending_input=false, wait_on=NULL, wait_reason=NULL, nudge_id=NULL, nudged_at=NULL, last_heartbeat_at=NULL, busy_renews=0, no_advance_renews=0`
	tag, err := tx.Exec(ctx, `
		UPDATE tasks SET stage=$2, stage_entered_at=now(), `+extra+`
		WHERE id=$1 AND stage=$3`, taskID, toStage, from)
	if err != nil {
		return "", err
	}
	if tag.RowsAffected() == 0 {
		return "", &GuardError{Code: GuardStage, Detail: "the row moved — server-arbitrated refusal (or terminal: RC5)"}
	}
	if err := writeTransition(ctx, txQ{tx}, taskID, from, toStage, evidenceURL, actor); err != nil {
		return "", err
	}
	return toStage, nil
}

// bounceImplementer resolves the bounce's re-dispatch target (#1959):
// the ORIGINAL IMPLEMENTER. implementer_session is the forward exit's
// capture (the worker that moved the row to in_review) and survives the
// whole review lifecycle. The fallback preserves the LEGACY no-persona
// retain semantics for pre-migration rows (their retained
// assignee_session IS the implementer — a live persona claim means the
// column holds the reviewer's identity or the mint→stamp window's NULL,
// neither of which is a legal bounce target). "" = no original known:
// the bounce falls back to a fresh-implementer spawn.
func bounceImplementer(cur *Task) string {
	if cur.ImplementerSession != "" {
		return cur.ImplementerSession
	}
	if cur.ClaimPersona == "" && cur.AssigneeSession != "" {
		return cur.AssigneeSession
	}
	return ""
}

// bounceImplementerGone reports whether the bounce's re-dispatch target
// is PROVABLY dead — the review-lane lease-hold ruling's wedge-feeder
// close (the 2026-12-14 finding): a bounce re-claim minted for a DEAD
// implementer is a workerless claim nobody can serve; its lease lapses
// through the full ladder (nudge → sentinel → wedge) and the row
// terminalizes on a timer — the exact production shape (a merged,
// reviewer-approved story failed purely on lease bookkeeping, then
// auto-re-queued). When the target is provably gone the bounce falls
// back to the fresh-implementer spawn arm (bounceTx with "") — a
// BORN-ALIVE worker serves the re-claim and closes the work.
//
// Provably dead means the platform's own death evidence:
//   - the session_index's durable death mark (#1882 — every
//     platform-initiated delete writes it; a death-marked phrase still
//     resolves through LookupSessionIDByPhrase, so the raw id is checked
//     for BOTH identity forms), or
//   - the pod's record truth (the #2124 AssigneeDeathSource seam, when
//     installed) reporting the record gone.
//
// An UNREGISTERED ref (no row at all) is NOT dead — resolution never
// makes an id unaddressable (#1663), and the #1959 legacy retain
// semantics keep their pinned shape for pre-registry rows. A consult
// error degrades to not-dead (the re-dispatch proceeds; the ladder
// still owns a genuinely-dead target's convergence).
//
// q is the caller's Queryer: the one caller (moveStageTx's bounce arm)
// holds a board-pool transaction and passes txQ{tx} — reading over
// s.q() there took a second connection from the same pool (#2535
// class, found by pkg/lint/txacquire).
func (s *Service) bounceImplementerGone(ctx context.Context, q Queryer, ws, ref string) bool {
	if ws == "" || ref == "" {
		return false
	}
	raw := ref
	if shortid.IsShortIDForm(ref) {
		var err error
		raw, err = LookupSessionIDByPhrase(ctx, q, ws, ref)
		if err != nil || raw == "" {
			return false // degraded posture: the ref stays addressable (#1663)
		}
	}
	var marked bool
	if err := q.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM session_index si
			WHERE si.workspace_id = $1
			  AND si.deleted_at IS NOT NULL
			  AND (si.session_id = $2 OR lower(si.short_id) = lower($3)))`,
		ws, raw, ref).Scan(&marked); err != nil {
		slog.WarnContext(ctx, "board: bounce implementer death-mark consult failed — keeping the re-dispatch target",
			"implementer", ref, "err", err.Error())
		return false
	}
	if marked {
		return true
	}
	if s.death != nil {
		gone, err := s.death.SessionRecordGone(ctx, raw)
		if err == nil && gone {
			return true
		}
	}
	return false
}

// resolveImplementerRef maps a PHRASE-form implementer identity to the
// raw harness id (#1959c — the consumption-side resolution feeding both
// raw-keyed bounce consumers; see redispatchBounce). Raw/legacy refs
// pass through unchanged and consult nothing (the #1663 lesson:
// resolution never makes an id unaddressable); a phrase resolves via
// the platform registry (session_index) scoped to the task's project's
// target workspace. Best-effort by the read edge's degraded posture:
// an unresolved phrase keeps the stored ref — the consults then hit the
// seams' honest-unknown arm (the production adapters answer unknown for
// an absent registry row; the scan skips, the bounce's delivery
// failure drives the fresh-worker fallback), never a false death or a
// false zero for a verdict the consult could not actually reach
// (the 2026-12-20 storm's class).
func (s *Service) resolveImplementerRef(ctx context.Context, taskID, ref string) string {
	if !shortid.IsShortIDForm(ref) {
		return ref
	}
	var ws string
	if err := s.q().QueryRow(ctx,
		`SELECT p.target_workspace_id::text FROM tasks t JOIN projects p ON p.id = t.project_id
		 WHERE t.id::text = $1`, taskID).Scan(&ws); err != nil {
		// Transient DB error and genuinely-unknown workspace share the
		// degraded posture (stored ref kept), but the log names which
		// one fired — never misattribute an outage (review r2 minor).
		slog.WarnContext(ctx, "board: bounce implementer phrase unresolved — task workspace lookup failed; keeping the stored ref",
			"task_id", taskID, "implementer", ref, "err", err.Error())
		return ref
	}
	if ws == "" {
		slog.WarnContext(ctx, "board: bounce implementer phrase unresolved — task workspace unknown; keeping the stored ref",
			"task_id", taskID, "implementer", ref)
		return ref
	}
	raw, err := LookupSessionIDByPhrase(ctx, s.q(), ws, ref)
	if err != nil {
		slog.WarnContext(ctx, "board: bounce implementer phrase lookup failed — keeping the stored ref",
			"task_id", taskID, "implementer", ref, "err", err.Error())
		return ref
	}
	if raw == "" {
		slog.WarnContext(ctx, "board: bounce implementer phrase resolves to no live session — keeping the stored ref (the consults answer unknown on the unresolved ref — never a verdict from an identity the consult cannot reach; the bounce's own delivery failure still drives the fresh-worker fallback)",
			"task_id", taskID, "implementer", ref)
		return ref
	}
	return raw
}

// bounceTx mints the #1959 bounce re-claim: fresh token + lease,
// attempts untouched (flag=false — the throttle never rolls it back),
// claim persona cleared (the bounced claim is implementer-class), and —
// when the original implementer is known — assignee_session stamped
// with it IN the mint statement (the never-token-less invariant holds
// by construction; no async stamp is awaited). The returned nudge
// carries either the re-dispatch target (existing-session delivery
// post-commit) or the fresh-spawn arm (no identity). implementer=""
// mints assignee_session=NULL for the fallback's fresh worker, whose
// guarded spawn-stamp then records the fresh identity.
//
// The seat class follows design 0082 §4.2 rules 2-3: a continuation
// spends the story's credit; without one (or for the dead-implementer
// fallback, implementer="") the bounce is an admission and mints a fresh
// credit. bounceTxClass takes the class an Admit decision already chose.
func (s *Service) bounceTx(ctx context.Context, tx pgx.Tx, taskID, implementer string, actor Actor) (string, nudge, error) {
	credit, err := continuationCreditTx(ctx, tx, taskID)
	if err != nil {
		return "", nudge{}, err
	}
	return s.bounceTxClass(ctx, tx, taskID, implementer, actor, continuationClass(credit && implementer != ""))
}

func (s *Service) bounceTxClass(ctx context.Context, tx pgx.Tx, taskID, implementer string, actor Actor, class string) (string, nudge, error) {
	token := uuidNew()
	var assignee *string // nil = the fresh-worker fallback's unstamped shape
	if implementer != "" {
		assignee = &implementer
	}
	tag, err := tx.Exec(ctx, `
		UPDATE tasks SET stage='in_progress', stage_entered_at=now(),
			claim_token=$2, lease_expires_at=now()+make_interval(secs=>$3::float8), last_progress_at=now(),
			assignee_session=$4, claim_incremented_attempts=false, claim_persona=NULL,
			claim_admission=$5, continuation_credit=($5 = 'admitted'), continuation_pending_at=NULL, admission_queued_at=NULL,
			pending_input=false, pending_origin=NULL, wait_on=NULL, wait_reason=NULL,
			nudge_id=NULL, nudged_at=NULL, last_heartbeat_at=NULL, busy_renews=0, no_advance_renews=0
		WHERE id=$1 AND stage='in_review' AND NOT paused`,
		taskID, token, s.cfg.LeaseDuration.Seconds(), assignee, class)
	if err != nil {
		return "", nudge{}, err
	}
	if tag.RowsAffected() == 0 {
		return "", nudge{}, &GuardError{Code: GuardStage, Detail: "row moved, paused, or terminal — the write is a no-op (RC5; a done/failed row never mints a worker, the 2026-12-14 dispatch-race finding)"}
	}
	if implementer != "" {
		return StageInProgress, nudge{taskID: taskID, token: token, redispatch: implementer}, nil
	}
	return StageInProgress, nudge{taskID: taskID, token: token, spawn: true}, nil
}

// exitPendingReclaim is the flag-clear's re-claim branch (000050: this
// clears the flag, resets the ledger, LANDS the enumerated in_progress
// end state, and mints the fresh claim): fresh token+lease with the
// recorded identity cleared (the interim-state shape), the superseded
// session aborted (its question is void with the exit — the interrupt
// seam, merged-doc §4.1), and the fresh worker spawned after commit.
func (s *Service) exitPendingReclaim(ctx context.Context, tx pgx.Tx, actor Actor, cur *Task) (string, bool, nudge, error) {
	token := uuidNew()
	// stage='in_progress' is explicit: a no-op for the common
	// worker-origin park (the row kept in_progress), and the enumerated
	// LANDING for a drift_review park on in_review — the real stage moves
	// with the re-claim, and the transition row below records that move.
	// The re-claim MINT also clears the typed wait (the episode rule).
	tag, err := tx.Exec(ctx, `
		UPDATE tasks SET stage='in_progress', stage_entered_at=now(), pending_input=false, pending_origin=NULL,
			wait_on=NULL, wait_reason=NULL,
			nudge_id=NULL, nudged_at=NULL, last_heartbeat_at=NULL, busy_renews=0, no_advance_renews=0,
			claim_token=$2, lease_expires_at=now()+make_interval(secs=>$3::float8), last_progress_at=now(),
			assignee_session=NULL, implementer_session=NULL, claim_incremented_attempts=false, claim_persona=NULL, attempts=0,
			claim_admission='admitted', continuation_credit=true, continuation_pending_at=NULL, admission_queued_at=NULL,
			failure_count=0, last_attempt_failed=false, last_failure_at=NULL
		WHERE id=$1 AND pending_input AND stage NOT IN ('done','failed')`,
		cur.ID, token, s.cfg.LeaseDuration.Seconds())
	if err != nil {
		return "", false, nudge{}, err
	}
	if tag.RowsAffected() == 0 {
		return "", false, nudge{}, &GuardError{Code: GuardStage, Detail: "row moved — the exit raced (server-arbitrated)"}
	}
	if cur.Stage != StageInProgress {
		// A real stage move accompanies the flag-clear (the drift_review
		// shape): the transition row audits the MOVE; the flag event
		// below audits the flag side for every exit.
		if err := writeTransition(ctx, txQ{tx}, cur.ID, cur.Stage, StageInProgress, "", actor); err != nil {
			return "", false, nudge{}, err
		}
	}
	if _, err := recordEventTx(ctx, tx, cur.ProjectID, engineEventID("flagclear", cur.ID, cur.Attempts), "pending_input_flag",
		"task", cur.ID, actor, map[string]any{"task_id": cur.ID, "flag": false, "reclaimed": true}); err != nil {
		return "", false, nudge{}, err
	}
	return StageInProgress, true, nudge{taskID: cur.ID, token: token, spawn: true, abortAssignee: cur.AssigneeSession}, nil
}

// --- Heartbeat (nudge response) + throttle -------------------------------------------

// heartbeatFutureTolerance bounds honest client-clock drift: an
// observedProgressAt up to this far ahead of the SERVER clock is
// accepted (and simply ignored — the response stamp is NEVER stored
// now), while a stamp beyond it is a hallucinated estimate, not
// evidence, and rejects outright (#1847 PR1: the C1 incident class — a
// stored future watermark locked a worker out of its own lease). The
// response stamp is no longer a progress writer at all (the heartbeat
// handler COUNTS, it never CREDITS — the v0.44.19 no-advance fix), so
// the guard survives purely as input hygiene: a far-future stamp is
// rejected, a near-future one tolerated. PAST-skewed client stamps were
// always client-trusted (the comparison is server-clock vs the arrival
// record, last_heartbeat_at).
const heartbeatFutureTolerance = 2 * time.Minute

// Heartbeat is the NUDGE-RESPONSE channel (item 6 amendment,
// 2026-10-28: "when we nudge, we also require the call to
// board_heartbeat, rather than having to history dive").
//
// The PERIODIC self-report semantics are DEAD: a heartbeat on a row
// carrying NO live nudge never extends the lease — there is no standing
// renewal discipline anywhere (liveness is platform-observed: the v3
// presence consult under the ladder, and the observed-active deferral
// for diagnostic-class rows — a session streaming/tool-calling is
// ALIVE however quietly it heartbeats; the reconciler holds such
// claims, it never asks them to keep a cadence). The
// call still validates the claim (409 claim_token arbitration,
// unchanged) and records the arrival (last_heartbeat_at, server clock)
// — the ordinal input the wedge predicate reads: a heartbeat arriving
// AFTER nudged_at is the strong ALIVE signal OR'd in at every rung of
// the ladder, and the ONLY wedge detector when no liveness source can
// answer (deliver-a-message + call-a-tool is the harness-agnostic
// floor).
//
// A heartbeat on a NUDGED row (nudge_id set) is the response the nudge
// prose demands ("First RESPOND (call board_heartbeat once) to confirm
// you are active"): below the #2044 orbit cap the lease renews and the
// nudge slot clears — the worker may then run long commands safely —
// while the response itself never credits progress: it always counts a
// no-advance cycle (motion evidence belongs to the observer, in the
// reconciler). At the cap the response DECLINES (slot armed, lease
// frozen) and the next lapse lands the wedge verdict. Requires the
// matching claim token; #1847 rejects a far-future declared stamp.
//
// LEASE LIVENESS (the 2026-12-14 pod-restart ruling, slots.go): the
// response arm and the advisory arrival BOTH require a LIVE lease —
// renewals extend live leases only; they never resurrect a lapsed
// one. A restored session (the pod restarted under it) heartbeating
// its pre-restart charter after the lease lapsed gets the honest
// refusal — the charter is dead, re-read — and its evidence feeds
// nothing: no renewal, no sentinel clear, no arrival record (the
// ladder's response-evidence rung keys on last_heartbeat_at, so a
// recorded arrival on a lapsed row would resurrect through the
// reconciler's belt). A lapsed claim is RC1's to reclaim; the
// platform's own observation-driven deferrals (#2100) keep their
// reviewed semantics — this closes the WORKER-CHANNEL resurrection
// vector only.
func (s *Service) Heartbeat(ctx context.Context, actor Actor, taskID, shortIDOrID string, observedProgressAt time.Time) (HeartbeatResult, error) {
	t, err := s.resolveTaskForActor(ctx, actor, pick(taskID, shortIDOrID))
	if err != nil {
		return HeartbeatResult{}, err
	}
	// A live claim exists in in_progress (the worker grant/re-claim)
	// and in in_review (the stage-persona claim — a persona worker
	// holds the same token+lease). An UNCLAIMED in_review row has a
	// NULL token and rejects (empty token never matches) — today's
	// semantics, unchanged. 000050: a flagged row (the old
	// pending_input stage) rejects the same way — the input wait
	// suspends the claim lifecycle, and the resume lane re-arms the
	// lease itself.
	claimStage := (t.Stage == StageInProgress || (t.Stage == StageInReview && t.ClaimToken != "")) && !t.PendingInput
	if !claimStage || actor.ClaimToken == "" || actor.ClaimToken != t.ClaimToken {
		return HeartbeatResult{}, &GuardError{Code: GuardClaimToken, Detail: "heartbeat requires a live claim (stage + token)"}
	}
	// RC-B S1 back-fill: a heartbeat is SUBSEQUENT EVIDENCE OF THE
	// CLAIM — the caller holds the live token only the chartered
	// session possesses. When the row's assignee stamp is missing
	// (lost write, exhausted retries) and the caller carries a session
	// identity, the stamp is re-filled HERE: the observation plane
	// (ladder refs, nudges, badge) keys on assignee_session, so this
	// one write turns a lost stamp from permanent blindness into a
	// bounded gap — eventually-true, never write-once. Best-effort by
	// design: the back-fill's failure never fails the heartbeat.
	s.backfillAssigneeStamp(ctx, t, actor)
	serverNow := time.Now().UTC()
	// The heartbeat handler COUNTS, it never CREDITS (#2044 follow-up,
	// the v0.44.19 prod defect: probe task 615a8cf1 ran ~40 renewal
	// cycles over 2.5 days, no_advance_renews pinned at 0, wedged only
	// once the responder went silent). The declared watermark is NEVER
	// stored as progress and NEVER credited as motion: a responder that
	// stamps wall-clock now() makes the old `$2 > stage_entered_at`
	// predicate vacuously true, so the orbit cap could never trip for a
	// declarer. Every response (declared OR arrival-only) is now a
	// no-advance cycle that COUNTS against NoAdvanceHeartbeatCap; the
	// ONLY motion resets are the observer-side ones (the reconciler
	// renewal write zeroes the budget for movement/busy-backed
	// renewals; the claim/persona mints reset it) — that is where real
	// evidence lives. The response clock is last_heartbeat_at (server
	// clock) alone; last_progress_at stays worker-anchored to the claim
	// mint, which keeps BOTH the ladder's no-epoch-motion detector and
	// the heartbeat-lapse arm honest for the cap's final verdict.
	//
	// #1847 still guards the carried stamp's SHAPE: a stamp beyond the
	// skew tolerance ahead of the server clock is an estimate, not
	// evidence — reject it (the stamp is no longer stored, but a
	// hallucinated future stamp is still an input error). A stamp within
	// the tolerance is accepted and simply ignored (nothing stores it).
	if observedProgressAt.After(serverNow.Add(heartbeatFutureTolerance)) {
		return HeartbeatResult{}, &GuardError{Code: GuardInput, Detail: fmt.Sprintf(
			"observedProgressAt %s is stamped in the future (server clock %s) — future stamps are not progress evidence; send the timestamp of your LAST observed progress, never an estimate",
			observedProgressAt.Format(time.RFC3339), serverNow.Format(time.RFC3339))}
	}
	// The response arm: ONE guarded write decides atomically whether a
	// live nudge was answered. The nudge_id predicate makes the race
	// safe — a heartbeat landing between the reconciler's nudge send
	// and its row write either sees the slot (and clears it) or the
	// next sweep's predicate sees last_heartbeat_at > nudged_at. The
	// stillborn consultation is GONE from this path: a zero-turn
	// session cannot call tools, so it can never answer a nudge — the
	// wedge verdict owns corpses (the turnEvidence seam survives for
	// the #1959c bounce re-dispatch).
	//
	// #2044 (the heartbeat-orbit budget), COUNT-only: EVERY response —
	// declared or arrival-only — is a motionless cycle that increments
	// no_advance_renews. The client-clock motion-reset is GONE (the
	// v0.44.19 defect: it was vacuously true for a responder stamping
	// now, so the cap never tripped for a declarer). Below cap the
	// response still renews the lease and clears the sentinel slot
	// (presence is alive, the budget only counts); at cap it DECLINES:
	// the arrival is recorded (last_heartbeat_at), the cycle is
	// counted, the sentinel stays ARMED, and the lease is NOT extended
	// — so the next lapse proceeds to the wedge verdict instead of
	// renewing forever. All CASE arms read the PRE-update row (SQL
	// assignment semantics): "no_advance_renews < cap" is the count
	// BEFORE this cycle. The write touches NO progress clock —
	// last_progress_at stays anchored to the claim mint, so the
	// ladder's no-epoch-motion detector still reads the epoch as
	// motionless at the cap and the demotion lands the wedge.
	// The R1 response-quantum rule (0073 §1 R1, v3-only — lane 2): a
	// response that lands with no epoch advance renews for
	// NudgeMeasureWindow, not LeaseDuration — presence is not progress,
	// and the quantum follows the evidence class. The orbit's cost
	// becomes cap × window (matrix row 1's compression: claim→wedge
	// ≈30-40m, was 3h06m). The epoch-advance arm: the store-derived
	// transition/verdict belt (advanceClockSQL's read form — a
	// board_transitions row by the CALLER on this task newer than the
	// mint). Structurally unreachable today (any such transition moves
	// the row out of the response arm's claim stage — the mint is an
	// epoch's only in-place advance writer, the #2043 re-key's own
	// posture), but honestly derived, never hardcoded: a future
	// in-epoch advance write class earns the full window through the
	// belt, not through this branch's edit. v3-off and every
	// stale-channel workspace (the F8 coverage gate) keep the full
	// lease window — today's behavior verbatim.
	responseLeaseSeconds := s.cfg.LeaseDuration.Seconds()
	// Resolved ONLY for a slot-armed row (the response arm's own
	// predicate — an advisory heartbeat never renews, so it never pays
	// the gate consults).
	if s.cfg.LadderV3 && t.NudgeID != "" && s.taskLadderV3Active(ctx, t) &&
		!s.heartbeatResponseAdvanced(ctx, t, actor) {
		responseLeaseSeconds = s.cfg.nudgeMeasureWindowOrDefault().Seconds()
	}
	var lease, progress time.Time
	var postNoAdvance int
	var renewedSlot bool
	responded := false
	err = s.q().QueryRow(ctx, `
		UPDATE tasks SET last_heartbeat_at=now(), updated_at=now(),
			no_advance_renews=no_advance_renews+1,
			lease_expires_at=CASE WHEN no_advance_renews < $4
				THEN now()+make_interval(secs=>$2::float8) ELSE lease_expires_at END,
			nudge_id=CASE WHEN no_advance_renews < $4 THEN NULL ELSE nudge_id END,
			nudged_at=CASE WHEN no_advance_renews < $4 THEN NULL ELSE nudged_at END,
			busy_renews=CASE WHEN no_advance_renews < $4 THEN 0 ELSE busy_renews END
		WHERE id=$1 AND stage IN ('in_progress','in_review') AND claim_token=$3
		  AND NOT pending_input AND nudge_id IS NOT NULL
		  -- LEASE LIVENESS (slots.go): renewals extend live leases only —
		  -- a lapsed lease is never resurrected by the worker channel.
		  AND lease_expires_at IS NOT NULL AND lease_expires_at >= now()
		RETURNING lease_expires_at, no_advance_renews, (nudge_id IS NULL)`,
		t.ID, responseLeaseSeconds, actor.ClaimToken,
		s.cfg.NoAdvanceHeartbeatCap).Scan(&lease, &postNoAdvance, &renewedSlot)
	switch {
	case err == nil:
		responded = true
		// The response moved no progress clock: the row's standing
		// last_progress_at IS the answer (the claim mint), never an
		// echo of the (now-ignored) declared stamp.
		progress = derefTime(t.LastProgressAt)
		if !renewedSlot {
			// The declined response leaves the lease untouched —
			// surface the row's standing expiry, not the RETURNING
			// echo of an extension that did not happen.
			lease = derefTime(t.LeaseExpiresAt)
		}
		s.writeAudit(ctx, t.ProjectID, "heartbeat", "task", t.ID, actor)
		if postNoAdvance > 0 {
			// The motionless cycle is countable whether it renewed
			// (below cap) or declined (at cap) — the orbit's
			// always-on signature (#2044 R3).
			heartbeatNoAdvanceCycles.Inc()
		}
		if renewedSlot {
			// S4 (design 0072): the response-channel renewal is the
			// observation plane's STRONGEST alive signal — the worker
			// answered the sentinel with the tool the prose demanded.
			// Emitted after the guarded write committed (the sink
			// projects decisions, never attempts); fail-open like
			// every projection. A DECLINED response emits nothing —
			// the wedge verdict downstream carries the budget facts.
			s.emitLease(ctx, LeaseEvent{
				Kind: LeaseEventRenewed, TaskID: t.ID, TaskShortID: t.ShortID, ProjectID: t.ProjectID,
				Assignee: pick(t.AssigneeSession, actor.SessionID), Source: RenewSourceHeartbeat,
			})
		}
	case errors.Is(err, pgx.ErrNoRows):
		// No live nudge, or the claim raced/lapsed: record the arrival
		// — the advisory shape. The lease is NOT extended (the
		// standing discipline stays dead). LEASE LIVENESS (slots.go):
		// the arrival records on a LIVE lease, or on a lapsed row
		// carrying NO live sentinel (harmless — no renewal rung
		// consumes a bare heartbeat; the RC-B back-fill belt keys on
		// it). A LAPSED row with an ARMED sentinel is refused loudly:
		// recording its arrival would hand the ladder's response rung
		// (hbAfterNudge keys on last_heartbeat_at > nudged_at) false
		// evidence and resurrect through the reconciler's belt. The
		// live-lease race falls through the token re-check below.
		lease = derefTime(t.LeaseExpiresAt)
		progress = derefTime(t.LastProgressAt)
		tag, terr := s.q().Exec(ctx, `
				UPDATE tasks SET last_heartbeat_at=now(), updated_at=now()
				WHERE id=$1 AND stage IN ('in_progress','in_review') AND claim_token=$2 AND NOT pending_input
				  AND (nudge_id IS NULL OR (lease_expires_at IS NOT NULL AND lease_expires_at >= now()))`,
			t.ID, actor.ClaimToken)
		if terr != nil {
			return HeartbeatResult{}, terr
		}
		if tag.RowsAffected() == 0 {
			return HeartbeatResult{}, &GuardError{Code: GuardClaimToken, Detail: "the claim moved or its lease lapsed during the heartbeat — re-read the task (the token no longer arbitrates a live lease)"}
		}
	default:
		return HeartbeatResult{}, err
	}
	res := HeartbeatResult{Extended: renewedSlot, LeaseExpiresAt: lease, LastProgressAt: progress}
	switch {
	case !responded:
		res.Reason = "no active lease nudge — periodic heartbeats do not extend the lease (no standing renewal discipline); respond when nudged"
	case !renewedSlot:
		// The budget decline names itself (#2044 R3 prose): the worker
		// answered, but presence alone stopped counting.
		res.Reason = fmt.Sprintf(
			"%d heartbeats without advancement (cap %d) — presence-only renewal is exhausted, the lease was not extended: advance the work for real (a stage move, or progress the platform can observe — re-declaring a heartbeat stamp credits nothing) or declare failure",
			postNoAdvance, s.cfg.NoAdvanceHeartbeatCap)
	}
	return res, nil
}

// ReportThrottle is the 429 path (§4.4): requeue to backlog WITHOUT
// attempt penalty + cooldown on both the task and the project's slots.
// One UPDATE guarded by stage='in_progress' AND token match — a pending_
// input or lapsed row is rejected exactly like the race case.
func (s *Service) ReportThrottle(ctx context.Context, actor Actor, taskID, shortIDOrID string, retryAfter time.Duration, requestID string) (*Task, error) {
	t, err := s.resolveTaskForActor(ctx, actor, pick(taskID, shortIDOrID))
	if err != nil {
		return nil, err
	}
	if t.Stage != StageInProgress || t.PendingInput || actor.ClaimToken == "" || actor.ClaimToken != t.ClaimToken {
		return nil, &GuardError{Code: GuardClaimToken, Detail: "a throttle concerns a live claim (stage + token guard)"}
	}
	if retryAfter <= 0 {
		retryAfter = s.cfg.ThrottleBackoff
	}
	p, err := s.store.resolveProject(ctx, s.q(), "", t.ProjectID)
	if err != nil {
		return nil, err
	}
	ew := &eventWriter{svc: s, projectID: p.ID, requestID: requestID, action: "report_throttle", itemKind: "task", itemID: t.ID, actor: actor}
	_, dup, err := ew.run(ctx, func(tx pgx.Tx) (map[string]any, error) {
		// The rollback consumes the provenance flag: an incrementing
		// grant's 429 rolls its increment back (net zero); a re-claim-
		// class token (flag=false) requeues with NO decrement — never
		// undercounted, never negative.
		tag, err := tx.Exec(ctx, `
			UPDATE tasks SET stage='backlog', stage_entered_at=now(),
				cooldown_until=now()+make_interval(secs=>$2::float8),
				claim_token=NULL, claim_admission=NULL, admission_queued_at=NULL, lease_expires_at=NULL, assignee_session=NULL, implementer_session=NULL,
				claim_incremented_attempts=false, claim_persona=NULL,
				nudge_id=NULL, nudged_at=NULL, last_heartbeat_at=NULL,
				attempts = attempts - CASE WHEN claim_incremented_attempts THEN 1 ELSE 0 END
			WHERE id=$1 AND stage='in_progress' AND claim_token=$3`,
			t.ID, retryAfter.Seconds(), actor.ClaimToken)
		if err != nil {
			return nil, err
		}
		if tag.RowsAffected() == 0 {
			return nil, &GuardError{Code: GuardClaimToken, Detail: "the claim lapsed or moved — the throttle race case"}
		}
		if _, err := tx.Exec(ctx, `
			UPDATE projects SET slot_cooldown_until=now()+make_interval(secs=>$2::float8) WHERE id=$1`,
			p.ID, retryAfter.Seconds()); err != nil {
			return nil, err
		}
		if err := writeTransition(ctx, txQ{tx}, t.ID, StageInProgress, StageBacklog, "", actor); err != nil {
			return nil, err
		}
		return map[string]any{"task_id": t.ID, "stage": StageBacklog}, nil
	})
	if err != nil {
		return nil, err
	}
	_ = dup
	out, err := s.store.resolveTask(ctx, s.q(), p.ID, t.ID)
	if err != nil {
		return nil, err
	}
	// #1922: the throttle echo rides the read-edge phrase translation.
	s.translateTaskReads(ctx, out)
	return out, nil
}

// resolveTaskForActor resolves a task through the actor's scope: the
// agent surfaces read workspace-scoped (r1-S1 — an unscoped read leaked
// cross-tenant rows and claim tokens; #1832 WS2 extends the scoping to
// the manager-grade agent surface — same pod, same binding); manager
// surfaces resolve by id (ownership follows via requireOwner).
func (s *Service) resolveTaskForActor(ctx context.Context, actor Actor, ref string) (*Task, error) {
	if isAgentSurface(actor.Surface) && actor.WorkspaceID != "" {
		return s.store.resolveTaskInWorkspace(ctx, s.q(), actor.WorkspaceID, ref)
	}
	return s.store.resolveTask(ctx, s.q(), "", ref)
}

// isAgentSurface reports whether the surface is one of the in-pod
// agent projections (worker or manager-grade) — the two surfaces the
// caller-workspace binding governs.
func isAgentSurface(surface string) bool {
	return surface == SurfaceAgent || surface == SurfaceAgentManager
}

// effectivePausedTx reports the #1744 pause state as ONE predicate: a
// task is effectively paused when IT is paused, its EPIC is paused, or
// its PROJECT is paused (query scoping — no duplicated flags; the claim
// predicates and the write guards read the same rule).
func (s *Service) effectivePausedTx(ctx context.Context, tx pgx.Tx, t *Task) (bool, error) {
	var epicStatus string
	var projectPaused bool
	if err := tx.QueryRow(ctx, `
		SELECT e.status, COALESCE(p.paused, false)
		FROM tasks t
		JOIN epics e ON e.id = t.epic_id
		JOIN projects p ON p.id = t.project_id
		WHERE t.id = $1`, t.ID).Scan(&epicStatus, &projectPaused); err != nil {
		return false, err
	}
	return t.Paused || epicStatus == EpicPaused || projectPaused, nil
}

// writeAudit persists a non-mutating action's audit row (reads/heartbeat).
func (s *Service) writeAudit(ctx context.Context, projectID, action, itemKind, itemID string, actor Actor) {
	ew := &eventWriter{svc: s, projectID: projectID, requestID: "", action: action, itemKind: itemKind, itemID: itemID, actor: actor}
	_, _, _ = ew.run(ctx, func(tx pgx.Tx) (map[string]any, error) {
		return map[string]any{"id": itemID}, nil
	})
}

func derefTime(t *time.Time) time.Time {
	if t == nil {
		return time.Time{}
	}
	return *t
}
