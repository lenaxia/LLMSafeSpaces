// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package board

import (
	"context"
	"errors"
	"log/slog"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
)

// engine.go — the dispatch engine (design §4.4). No in-memory scheduler
// state: the dispatcher is SQL plus a spawner; any API replica can run it
// and Postgres arbitrates every race. The engine is ownership-agnostic by
// construction (§4.7): it keys on rows, tokens, and the caller's WORKSPACE
// — never on user identity.

// eligibleProjectsSQL locks the least-served candidate-eligible project in
// the caller's workspace (the p CTE, design-verbatim): the EXISTS keeps a
// candidate-less project from winning the lock and starving others; the
// SLOT GATE is the project's own hard cap — its story-claim occupancy
// (slotOccupancyWhere, slots.go: live in_progress claims, unparked,
// lease-live) must be BELOW p.worker_slots for the project to be
// claimable. Owner ruling 2026-12-13 (tsk-fragrant-textile-loses):
// worker_slots is a claim-time HARD gate again — this SUPERSEDES design
// 0076 §4.2's preference downgrade; the re-arm wave serializes through
// this predicate (the workspace advisory lock + this row lock make the
// count-then-mint window atomic — the wave cannot bypass it), it does
// not race past it. The workspace FLEET predicate ($2, #2265 M2 /
// design 0076 §4) stays the workspace-wide bound — same release rules
// (parked rows and lapsed leases never occupy; reviewers are fleet
// members); the slot_cooldown predicate pauses throttled projects.
// #1747: p.paused parks every task under the project (query scoping —
// the pause lever's claim-side predicate).
const eligibleProjectsSQL = `
	SELECT p.id FROM projects p
	WHERE p.status = 'active'
	  AND NOT p.paused
	  AND p.target_workspace_id = $1::uuid
	  AND (p.slot_cooldown_until IS NULL OR p.slot_cooldown_until < now())
	  -- THE SLOT GATE (slots.go): never mint when the project is at its
	  -- worker_slots — in_use must never exceed the dial.
	  AND (SELECT count(*) FROM tasks ts
	       WHERE ts.project_id = p.id
	         AND ` + slotOccupancyWhere + `
	       ) < p.worker_slots
	  AND (SELECT count(*) FROM tasks tw
	       JOIN projects pw ON pw.id = tw.project_id
	       WHERE pw.target_workspace_id = p.target_workspace_id
	         AND ` + fleetOccupancyWhere + `
	       ) < $2
	  AND EXISTS (SELECT 1 FROM tasks t3 JOIN epics e3 ON e3.id = t3.epic_id
	              WHERE t3.project_id = p.id AND e3.status = 'active'
	                AND e3.deficit < e3.quantum
	                AND t3.kind = 'story'
	                AND t3.stage = 'backlog' AND NOT t3.is_blocked AND NOT t3.paused
	                AND NOT t3.pending_input
	                AND (t3.cooldown_until IS NULL OR t3.cooldown_until < now()))
	ORDER BY (SELECT min(e.vft) FROM epics e WHERE e.project_id = p.id AND e.status = 'active'
	          AND e.deficit < e.quantum
	          AND EXISTS (SELECT 1 FROM tasks t4 WHERE t4.epic_id = e.id
	                      AND t4.kind = 'story'
	                      AND t4.stage = 'backlog' AND NOT t4.is_blocked AND NOT t4.paused
	                      AND NOT t4.pending_input
	                      AND (t4.cooldown_until IS NULL OR t4.cooldown_until < now()))), p.id
	FOR UPDATE OF p SKIP LOCKED LIMIT 1`

// candidateSQL picks the ready-set winner in the locked project.
//
// CLAIM ORDER LIVES HERE — THE ONE PLACE (#1747 final ruling): claim
// order is deterministic FIFO over the ready set. No priority field, no
// position field, no ordering tool exists; a future ordering lever
// changes this ORDER BY alone. The one refinement (owner decision
// 2026-12-30, tsk-torrid-pulley-types — requeue.go): a story a fail
// verdict (or RC2's closed-unmerged re-entry) RE-QUEUED sorts ahead of
// never-started backlog, FIFO among the re-queued by requeued_at. It is
// an ordering KEY inside this one project's candidate selection, set
// only by the engine, never a priority field (#1747 / design 0082 Q7
// stand); cross-project fairness (eligibleProjectsSQL above) is
// unchanged, and the per-story review-round cap bounds how often a story
// can re-enter, so never-started stories cannot starve. The DRR
// predicates (deficit < quantum; the project's min-vft selection above)
// are engine-internal EPIC fairness, not an ordering lever.
// Paused rows (task-level) never qualify; the epic must be active and
// the project unpaused. kind='story' only (§7): wrap-up rows are
// engine-driven claims, NEVER served to worker spawns.
const candidateSQL = `
	SELECT t.id, t.attempts, t.requeued_at IS NOT NULL, COALESCE(t.implementer_session, '') FROM tasks t
	JOIN epics e ON e.id = t.epic_id AND e.status = 'active'
	WHERE t.project_id = $1::uuid
	  AND t.kind = 'story'
	  AND t.stage = 'backlog' AND NOT t.is_blocked AND NOT t.paused
	  AND NOT t.pending_input
	  AND (t.cooldown_until IS NULL OR t.cooldown_until < now())
	  AND e.deficit < e.quantum
	ORDER BY (t.requeued_at IS NULL), COALESCE(t.requeued_at, t.created_at) ASC, t.id ASC
	LIMIT 1 FOR UPDATE OF t SKIP LOCKED`

// claimMintSQL is the story-claim grant both mint sites (claimOnce,
// TaskStart) run. attempts has exactly ONE increment site on the claim
// path: here — and a RE-QUEUED row's claim consumes none (requeue.go: a
// review round is attempts-neutral, claim_incremented_attempts=false, the
// review-round cap bounds the loop). $3 is the implementer-affinity
// identity (NULL = a fresh spawn stamps the assignee): the affinity claim
// is stamped IN the mint, never a token-less in_progress row (the bounce
// discipline). requeued_at clears with the mint.
const claimMintSQL = `
		UPDATE tasks t SET stage='in_progress', stage_entered_at=now(),
			claim_token=gen_random_uuid(), assignee_session=$3, implementer_session=NULL, claim_persona=NULL,
			claim_admission='admitted', admission_queued_at=NULL,
			lease_expires_at=now()+make_interval(secs=>$2::float8),
			last_progress_at=now(), attempts=t.attempts + CASE WHEN t.requeued_at IS NULL THEN 1 ELSE 0 END,
			claim_incremented_attempts=(t.requeued_at IS NULL),
			requeued_at=NULL,
			-- the claim mint RESETS the lease-episode slots: a prior
			-- episode's nudge/heartbeat evidence must never inherit into
			-- the fresh claim (the review's stale-slot finding). The
			-- typed wait clears with the mint too (migration 000060:
			-- every mint clears wait_on/wait_reason — episode state).
			nudge_id=NULL, nudged_at=NULL, last_heartbeat_at=NULL, busy_renews=0, no_advance_renews=0,
			wait_on=NULL, wait_reason=NULL
		WHERE t.id=$1 AND t.stage='backlog'
		RETURNING t.id, t.short_id, t.project_id, t.epic_id, t.claim_token::text,
		          (SELECT p.target_workspace_id::text FROM projects p WHERE p.id = t.project_id),
		          t.lease_expires_at, t.attempts, t.review_rounds`

// ClaimNext is the dispatch-engine entry (worker surface; engine-internal
// per ruling R9 — the dispatch path claims-then-spawns). Caller-workspace
// binding is structural: a worker only ever claims projects whose target
// workspace IS its own. Returns a claim with a nil Task on an empty sweep
// — a normal outcome, not an error condition.
func (s *Service) ClaimNext(ctx context.Context, workerID, workspaceID string) (*Claim, error) {
	if s.flatAdmission(ctx) {
		// design 0082 S2: the flat policy's one decision point (admitctl.go).
		return s.claimNextFlat(ctx, workerID, workspaceID)
	}
	for round := 0; round < 2; round++ {
		claim, status, projectID, err := s.claimOnce(ctx, workerID, workspaceID)
		if err != nil {
			return nil, err
		}
		switch status {
		case "granted", "escalated":
			return claim, nil
		case "capped", "pressured", "suspended", "memory_deferred":
			// #1747 backpressure + the suspension freeze: the quiet
			// gates — the row stays ready, the sweep retries; reads
			// carry the informational note. #2265 M3: memory_deferred is
			// the memory guard's no-mint (same quiet class; the DECISION
			// is never silent — logged at the mint site).
			return nil, ErrNoCandidate
		case "project_empty":
			// Project-level rollover: the claimer locked p but the
			// candidate raced away (SKIP LOCKED) — reset THAT project's
			// deficits and retry once (bounded; never a loop).
			if round == 0 {
				if err := s.resetDeficits(ctx, &projectID, workspaceID); err != nil {
					return nil, err
				}
				continue
			}
			return nil, ErrNoCandidate
		case "none":
			// Dispatcher-level rollover: nothing claimable while at-quota
			// epics with candidates exist in scope — reset every deficit
			// in the claim's scope and retry once.
			if round == 0 {
				atQuota, err := s.atQuotaCandidatesExist(ctx, workspaceID)
				if err != nil {
					return nil, err
				}
				if atQuota {
					if err := s.resetDeficits(ctx, nil, workspaceID); err != nil {
						return nil, err
					}
					continue
				}
			}
			return nil, ErrNoCandidate
		}
	}
	return nil, ErrNoCandidate
}

// TaskStart is the manual one-off dispatch (§4.2, merged doc): targets a
// NAMED task, bypasses exactly three things (the p CTE's
// active-epic-project gate, the candidate predicate's e.status='active'
// requirement — scoped to draft∪active epics — and the DRR
// deficit<quantum eligibility; the DRR counters still advance). All other
// arbitration is identical to the engine's dispatch claim, with the
// workspace bound ENGINE-SIDE from the project row — no caller-supplied
// worker identity or workspace exists on any surface — followed by the
// same fresh spawn (R9).
func (s *Service) TaskStart(ctx context.Context, actor Actor, taskID, shortIDOrID, requestID string) (*Claim, error) {
	flat := s.flatAdmission(ctx)
	if flat {
		// design 0082 §4.6: the per-replica HTTP admission semaphore is
		// taken FIRST — a third concurrent HTTP admission is a retryable
		// 409 that never touches the board pool — and held until the
		// request ends.
		var release func()
		ctx, release = withAdmissionScope(ctx)
		defer release()
		if err := s.reserveAdmissionSlot(ctx); err != nil {
			return nil, err
		}
	}
	t, err := s.store.resolveTask(ctx, s.q(), "", pick(taskID, shortIDOrID))
	if err != nil {
		return nil, err
	}
	p, err := s.store.resolveProject(ctx, s.q(), "", t.ProjectID)
	if err != nil {
		return nil, err
	}
	// Workers delegate as the owning user (R7): the authz matrix is the
	// same for both manager and worker surfaces on this action.
	if err := requireOwner(actor, p.UserID, "task", pick(taskID, shortIDOrID)); err != nil {
		return nil, err
	}
	// §7 carve-out (judged AFTER ownership — a foreign row must not
	// reveal its kind, PR #2644 finding): wrap-up rows are engine-driven claims (the reviewer
	// persona's mint + the reconciler's re-claim pass own their whole
	// lifecycle) — a manual worker dispatch on one is never legal.
	if t.Kind == TaskKindWrapup {
		return nil, &GuardError{Code: GuardInput, Detail: "task_start refuses wrap-up rows — engine-driven review claims, never worker dispatches (epic wrap-up review §7)"}
	}
	if p.Status == ProjectArchived {
		return nil, &GuardError{Code: GuardProjectState, Detail: "archived projects refuse task_start (terminal storage stays closed)"}
	}
	if p.Paused {
		return nil, &GuardError{Code: GuardPaused, Detail: "the project is paused — pause stops new claims of every kind (#1747)"}
	}
	var epicStatus string
	if err := s.q().QueryRow(ctx, `SELECT status FROM epics WHERE id=$1`, t.EpicID).Scan(&epicStatus); err != nil {
		return nil, err
	}
	if epicStatus != EpicDraft && epicStatus != EpicActive {
		return nil, &GuardError{Code: GuardEpicState,
			Detail: "task_start is scoped to draft∪active epics (paused/completed/archived refuse; pause stops new claims of every kind)"}
	}
	if t.Paused {
		return nil, &GuardError{Code: GuardPaused, Detail: "the task is paused — no re-entry until resume (#1747)"}
	}
	if t.Stage != StageBacklog || t.IsBlocked {
		return nil, &GuardError{Code: GuardStage, Detail: "task_start targets a ready backlog task"}
	}
	if t.PendingInput {
		return nil, &GuardError{Code: GuardStage, Detail: "task_start refuses a pending_input-flagged row — the input wait suspends the claim lifecycle (000050)"}
	}
	// #1747 backpressure at the choke point's manual lever: a manual
	// dispatch over the concurrency caps is a 409 (the claim path's quiet
	// no-grant has no manual counterpart); SPAWN ADMISSION likewise
	// (#2265 M3: the admission-aware consult — pressure latch or memory
	// floor — replaces the anonymous Pressured() check; the loud 409
	// carries the guard's reason string, and the decision is logged,
	// never silent). The task stays backlog-ready either way.
	if deferred, reason := s.admissionDeferred(ctx, p.TargetWorkspaceID); deferred {
		s.logAdmissionDeferral(ctx, p.TargetWorkspaceID, p.ID, t.ID, reason)
		return nil, &GuardError{Code: GuardBackpressure, Detail: "the target workspace defers new claims (" + reason + ") — the task stays ready; retry when admission clears"}
	}
	// Suspension freeze (suspend.go): the manual lever refuses loud too
	// — the spawn would auto-RESUME a suspended workspace through the
	// activator. The task stays backlog-ready; task_start succeeds
	// after resume with no cleanup.
	if s.workspaceSuspended(ctx, p.TargetWorkspaceID) {
		return nil, &GuardError{Code: GuardBackpressure, Detail: "the target workspace is suspended — claims and dispatches resume when the workspace does (the freeze holds existing claims; no attempts burn)"}
	}
	if _, capDetail := concurrencyWaiting(s.concurrencyFor(ctx, p), s.cfg.UserClaimCap, s.cfg.GlobalClaimCap); capDetail != "" {
		return nil, &GuardError{Code: GuardConcurrency, Detail: "concurrency limit reached (" + capDetail + ") — the task stays ready; retry when a claim completes"}
	}
	// The race-window fault seam (the slot-gate live pins): a pause
	// landing between the resolve and the transaction is exactly the
	// window the under-lock re-check closes — the fixture holds it
	// open from here (taskstart.pre_tx) to prove the mint refuses.
	if err := s.failAt(ctx, "taskstart.pre_tx"); err != nil {
		return nil, err
	}

	tx, err := s.store.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	// design 0082 S2 (flat): the owner lock, then Admit under it — the
	// owner/instance caps re-checked atomically with the mint (§1.3.2),
	// and agent task_start through the narrow fairness belt. Lock order
	// owner → workspace → rows.
	if flat {
		if err := s.taskStartAdmitTx(ctx, tx, actor, p, t.ID); err != nil {
			return nil, err
		}
	}

	// The manual lever joins the fleet arbitration's serialization
	// scope (r0 #3): the same workspace advisory lock as claimOnce —
	// the cap binds exactly at both mint sites, and a manual dispatch
	// is not a fleet bypass (#2265 M2).
	if err := s.workspaceFleetLock(ctx, tx, p.TargetWorkspaceID); err != nil {
		return nil, err
	}

	// Workspace fleet cap + THE PROJECT SLOT GATE under the project row
	// lock (the same arbitration as claim_next — a manual dispatch is
	// not a fleet bypass; #2265 M2's workspace predicate stays, and the
	// 2026-12-13 slot-gate ruling restores the per-project hard cap: the
	// manual lever consumes worker_slots like every other story-claim
	// mint — slots.go). Over-cap is a loud 409, the task stays ready.
	var locked bool
	if err := tx.QueryRow(ctx, `
		SELECT p.id IS NOT NULL FROM projects p
		WHERE p.id=$1 AND p.status='active'
		  AND (p.slot_cooldown_until IS NULL OR p.slot_cooldown_until < now())
		  AND (SELECT count(*) FROM tasks ts
		       WHERE ts.project_id = p.id
		         AND `+slotOccupancyWhere+`
		       ) < p.worker_slots
		  AND (SELECT count(*) FROM tasks tw
		       JOIN projects pw ON pw.id = tw.project_id
		       WHERE pw.target_workspace_id = p.target_workspace_id
		         AND `+fleetOccupancyWhere+`
		       ) < $2
		FOR UPDATE OF p SKIP LOCKED`, p.ID, s.cfg.workerCapOrDefault()).Scan(&locked); err != nil {
		if err == pgx.ErrNoRows {
			return nil, &GuardError{Code: GuardProjectState, Detail: "the workspace fleet is at its worker cap, the project is at its worker_slots, or the project is cooled down — no slot for a manual dispatch (the task stays ready; retry when a claim completes)"}
		}
		return nil, err
	}

	// The named-task lock is SKIP LOCKED (the slot-gate lock discipline,
	// slots.go: an advisory-lock holder never BLOCKS on rows — a row
	// under a concurrent gate-checked mint (bounce, pending resume) or
	// manager write is a clean 409, never a wait under the fleet lock).
	cur, err := s.store.taskForUpdateSkipLocked(ctx, tx, t.ID)
	if err != nil {
		return nil, err
	}
	if cur == nil {
		return nil, &GuardError{Code: GuardConcurrency, Detail: "the row is under a concurrent write (a gated claim or a manager write) — retry; the task keeps its state"}
	}
	// Re-check ALL predicates under the row lock (r1-C5): a dependency
	// added in the resolve window must not be dispatched through, and a
	// PAUSE landing in the resolve→mint window must not mint through
	// either (the 2026-12-14 story-pause candidacy finding: pause
	// removes claim candidacy — pause.go's "pause gates claiming and
	// claim MINTS" — however late it landed).
	if cur.Stage != StageBacklog || cur.IsBlocked {
		return nil, &GuardError{Code: GuardStage, Detail: "the task left backlog or became blocked — server-arbitrated refusal"}
	}
	if cur.Paused {
		return nil, &GuardError{Code: GuardPaused, Detail: "the task is paused — no claim mint (pause removes claim candidacy until resume; #1747)"}
	}
	if cur.PendingInput {
		return nil, &GuardError{Code: GuardStage, Detail: "the row is pending_input-flagged — server-arbitrated refusal (000050)"}
	}

	// The escalation check mirrors the claim (pre-increment attempts >= N).
	// A re-queued row's claim consumes no attempt, so it is exempt: its
	// loop is bounded by the review-round cap (requeue.go).
	requeued := cur.RequeuedAt != nil
	if !requeued && cur.Attempts >= s.cfg.AttemptsCap {
		// Salvage-prefer terminal (§5.2): the manual dispatch's
		// exhaustion arm rides the SAME shared policy as claimOnce —
		// probe the seam under the row lock; differing salvage facts
		// depose-with-salvage instead of failing. Inert source / no
		// signals / identical facts ⇒ today's terminal below,
		// byte-identical.
		deposed, deposeEvt, deposedSession, err := s.salvageDeposeAtCap(ctx, tx, p.ID, cur, cur.Attempts)
		if err != nil {
			return nil, err
		}
		if deposed {
			if err := s.commitPublishing(ctx, tx, deposeEvt); err != nil {
				return nil, err
			}
			// The DEPOSED directive + drive poke: the claimOnce arm's
			// post-commit posture, verbatim.
			s.deliverDeposedDirective(ctx, p.ID, t.ID, t.ShortID, deposedSession)
			s.pokeDrive(p.ID)
			dt := s.mustTask(ctx, t.ID)
			s.translateTaskReads(ctx, dt)
			return &Claim{TaskID: t.ID, Escalated: true, Task: dt}, nil
		}
		// #1813 (r10): no overlay write here either — see claimOnce
		// (the invariant is rc1's; exhaustion is its own signal).
		// 000050: exhaustion lands FAILED (owner ruling: "exhausted
		// retries should be failed status") — pending_origin='escalated'
		// stays as provenance, but the STAGE is the failure terminus.
		if _, err := tx.Exec(ctx, `
			UPDATE tasks SET stage='failed', stage_entered_at=now(), pending_origin='escalated', pending_input=false,
				wait_on=NULL, wait_reason=NULL
			WHERE id=$1 AND stage='backlog'`, t.ID); err != nil {
			return nil, err
		}
		if err := writeTransition(ctx, txQ{tx}, t.ID, StageBacklog, StageFailed, "",
			Actor{Kind: ActorSystem, Surface: SurfaceReconciler}); err != nil {
			return nil, err
		}
		// `stage` is the ORIGIN (the row failed FROM backlog here) — the
		// same convention the reconciler's escalate emitter uses, so the
		// wake renders its honest from on every exhaustion terminus.
		evt, err := recordEventTx(ctx, tx, p.ID, engineEventID("escalate", t.ID, cur.Attempts), "escalate",
			"task", t.ID, Actor{Kind: ActorSystem, Surface: "engine"},
			map[string]any{"task_id": t.ID, "attempts": cur.Attempts, "exhausted": true, "stage": StageBacklog})
		if err != nil {
			return nil, err
		}
		if err := s.commitPublishing(ctx, tx, evt); err != nil {
			return nil, err
		}
		// #2265 M1: the exhaustion arm's terminal write ends the
		// episode's claims — the pre-update row's identities drain
		// post-commit (typically none: a backlog row's identity was
		// cleared by the reclaim that re-queued it — the collector is
		// the belt for a surviving last implementer, same as the
		// deposed-directive arm above).
		s.archiveSessions(ctx, s.terminalArchiveCandidates(cur, ArchiveReasonExhausted))
		// #1922: the escalated echo's task copy rides the same read-edge
		// translation (assignee is NULL on this path today; uniform guard).
		et := s.mustTask(ctx, t.ID)
		s.translateTaskReads(ctx, et)
		return &Claim{TaskID: t.ID, Escalated: true, Task: et}, nil
	}

	var affinity string
	if requeued && s.implementerAffinity(ctx, txQ{tx}, p.TargetWorkspaceID, cur.ImplementerSession) {
		affinity = cur.ImplementerSession
	}
	var c Claim
	var lease time.Time
	var attemptsDone, roundsDone int
	if err := tx.QueryRow(ctx, claimMintSQL,
		t.ID, s.cfg.LeaseDuration.Seconds(), nilIfEmpty(affinity)).
		Scan(&c.TaskID, &c.ShortID, &c.ProjectID, &c.EpicID, &c.ClaimToken, &c.WorkspaceID, &lease, &attemptsDone, &roundsDone); err != nil {
		if err == pgx.ErrNoRows {
			// The claim-time stage re-check (the 2026-12-14 dispatch-race
			// finding): a DONE/FAILED row never mints a worker. The
			// under-lock re-check already refuses a moved row; the
			// explicit stage predicate makes the mint true BY PREDICATE
			// too — a miss here is a raced row, the server-arbitrated
			// 409 the stage guards own.
			return nil, &GuardError{Code: GuardStage, Detail: "the row moved at the mint (server-arbitrated) — the task keeps its state"}
		}
		return nil, err
	}
	c.LeaseExpiresAt = lease
	c.Assignee = affinity // "" = stamped at spawn (R9)
	if _, err := tx.Exec(ctx, `
		UPDATE epics SET vft=vft+1, deficit=deficit+1
		WHERE id=(SELECT epic_id FROM tasks WHERE id=$1)`, t.ID); err != nil {
		return nil, err
	}
	if err := writeTransition(ctx, txQ{tx}, t.ID, StageBacklog, StageInProgress, "",
		Actor{Kind: ActorUser, UserID: actor.UserID, Surface: actor.Surface}); err != nil {
		return nil, err
	}
	evtID := requestID
	if evtID == "" {
		evtID = claimEventID("task_start", t.ID, attemptsDone, roundsDone, requeued)
	}
	evt, err := recordEventTx(ctx, tx, p.ID, evtID, "task_start", "task", t.ID,
		actor, withClaimNote(map[string]any{"task_id": t.ID, "attempts": attemptsDone}, requeued, affinity))
	if err != nil {
		return nil, err
	}
	if err := s.commitPublishing(ctx, tx, evt); err != nil {
		return nil, err
	}
	s.dispatchClaim(ctx, &c, affinity)
	c.Task = s.mustTask(ctx, t.ID)
	// #1922 (review round 2, finding 4): the task copy resolves AFTER
	// the spawn launch, so a sync/fast spawner's stamp is already on the
	// row — translate the echo's copy at this public edge. c.Assignee
	// is deliberately NOT read here: spawnSync writes it on its own
	// goroutine (unsynchronized vs the handler's marshal — a pre-
	// existing race); see the PR body's precise window disclosure.
	s.translateTaskReads(ctx, c.Task)
	return &c, nil
}

// engineEventID builds a deterministic system event id (attempt-consuming
// grant episodes are unique by task+attempts; a re-queued grant consumes
// none — claimEventID adds the review round; replays are inert by the
// (project_id, id) PK).
func engineEventID(action, taskID string, attempts int) string {
	return "engine:" + action + ":" + taskID + ":" + itoa(attempts)
}

// claimEventID is the grant event's id. A re-queued row's claim consumes
// no attempt (requeue.go), so task+attempts no longer names the episode:
// it would repeat the id of the claim that set that attempts value and
// ON CONFLICT DO NOTHING would drop the event. The review round names a
// re-queued claim's episode instead (each requeue increments it once).
func claimEventID(action, taskID string, attempts, reviewRounds int, requeued bool) string {
	id := engineEventID(action, taskID, attempts)
	if requeued {
		id += ":r" + itoa(reviewRounds)
	}
	return id
}

// fpClaimPreMint is the claim arbitration's fault seam (the kill-test
// pattern: a fault between the fleet count and the mint, after the
// project row lock). The r0 #3 race fixture arms a barrier here — two
// claimers on different projects, both counts read pre-mint, both
// released to mint together — the exact window the workspace advisory
// lock makes atomic.
const fpClaimPreMint = "claim.pre_mint"

// fpClaimPostCensus is the owner-census-then-mint window (see claimOnce).
const fpClaimPostCensus = "claim.post_census"

// claimOnce runs one claim round in its own transaction: lock project →
// lock candidate → grant (the ONLY attempts increment) or escalate
// (pre-increment attempts >= N withholds the grant) → DRR counters.
// workspaceFleetLock is #2265 M2's race-exactness arm (the r0
// review's finding #3): the fleet predicate counts claimed rows
// across EVERY project targeting the workspace, but the project row
// lock only serializes the ONE project being arbitrated — two
// concurrent claimers on different projects both read pre-mint
// counts and both grant, transiently overshooting the cap (the old
// per-project predicate was race-exact only because its lock scope
// equaled its count scope). The workspace-scoped advisory xact lock
// closes the count-then-mint window: the cap binds exactly, whatever
// the project count. Taken as the FIRST statement of the arbitration
// transaction at both mint sites (before any row lock) — one lock
// order, no inversion; unrelated workspaces hash to independent keys
// and never serialize against each other.
func (s *Service) workspaceFleetLock(ctx context.Context, tx pgx.Tx, workspaceID string) error {
	_, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1::text, 0))`, workspaceID)
	return err
}

func (s *Service) claimOnce(ctx context.Context, workerID, workspaceID string) (*Claim, string, string, error) {
	tx, err := s.store.pool.Begin(ctx)
	if err != nil {
		return nil, "", "", err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	// The fleet arbitration's serialization scope (r0 #3): the advisory
	// lock makes the workspace's count-then-mint window atomic across
	// projects — see workspaceFleetLock. Claimers of OTHER workspaces
	// proceed concurrently (independent keys).
	if err := s.workspaceFleetLock(ctx, tx, workspaceID); err != nil {
		return nil, "", "", err
	}

	// THE QUOTA EVICTION (the owner's 2026-12-21 ruling): at the worker
	// cap the dispatch EVICTS the oldest surplus worker — never blocks.
	// Runs INSIDE the fleet lock (the same serialization scope as the
	// count-then-mint window); the attempts are PRESERVED (the
	// eviction is the quota's, never the worker's failure) and the
	// session archives through the M1 seam. A workspace under cap
	// returns zero evictions — today's behavior byte-identical. The
	// eviction's audit event rides THIS transaction's tail publish (the
	// commitPublishing below is variadic — one commit, both events, the
	// eviction's first).
	evicted, quotaEvt, err := s.evictQuotaSurplusOnce(ctx, tx, workspaceID)
	if err != nil {
		return nil, "", "", err
	}

	var projectID string
	if err := tx.QueryRow(ctx, eligibleProjectsSQL, workspaceID, s.cfg.workerCapOrDefault()).Scan(&projectID); err != nil {
		if err == pgx.ErrNoRows {
			return nil, "none", "", nil
		}
		return nil, "", "", err
	}

	// The count-then-mint window's fault seam (r0 #3's race pin): a
	// racer armed here has already read the fleet count (and holds its
	// project's row lock) but has not minted — the concurrency-race
	// fixtures park TWO claimers on different projects inside this
	// window to force the exact overlap the advisory lock closes.
	if s.failpoint != nil {
		if ferr := s.failpoint(fpClaimPreMint); ferr != nil {
			return nil, "", projectID, ferr
		}
	}

	var taskID, implementer string
	var attempts int
	var requeued bool
	if err := tx.QueryRow(ctx, candidateSQL, projectID).Scan(&taskID, &attempts, &requeued, &implementer); err != nil {
		if err == pgx.ErrNoRows {
			// Locked the project, no candidate: project-level emptiness.
			return nil, "project_empty", projectID, nil
		}
		return nil, "", "", err
	}

	// #1747 backpressure — the claim choke point's QUIET gates (over-cap
	// and pressure are never errors; the row stays ready and the sweep
	// retries; reads surface waiting_on / backpressure informational
	// notes). (a) SPAWN ADMISSION (#2265 M3, design 0076 §5.1): the
	// admission-aware consult — the #1747 pressure latch (pod health)
	// OR the memory floor (SpawnDefer) — replaces the anonymous
	// Pressured() check; a deferred verdict is a quiet no-mint that
	// LOGS its decision (never silent), the row never moves, attempts
	// never burn. (b) the concurrency caps: per-owner and per-instance
	// in_progress bounds — the counts ride inFlightCountsForProject
	// (service.go: the engine and reconciler stay ownership-agnostic BY
	// CONSTRUCTION, §4.7 — this file never reads the owner column).
	counts, targetWS, err := s.inFlightCountsForProject(ctx, tx, projectID)
	if err != nil {
		return nil, "", "", err
	}
	if deferred, reason := s.admissionDeferred(ctx, targetWS); deferred {
		s.logAdmissionDeferral(ctx, targetWS, projectID, taskID, reason)
		return nil, "memory_deferred", projectID, nil
	}
	// Suspension freeze (suspend.go): a suspended workspace grants
	// nothing — the fresh worker's spawn would auto-RESUME the
	// workspace through the activator (the platform suspended it; the
	// board must not lift that), and a minted claim nobody can serve
	// burns an attempt on lapse. Quiet no-grant, the pressure gate's
	// shape: the row stays ready, the sweep re-drives after resume.
	if s.workspaceSuspended(ctx, targetWS) {
		return nil, "suspended", projectID, nil
	}
	if counts.UserAtCap(s.cfg.UserClaimCap) || counts.GlobalAtCap(s.cfg.GlobalClaimCap) {
		return nil, "capped", projectID, nil
	}
	// The owner-census window's fault seam (design 0082 §8.2.2): a racer
	// parked here has read the owner census and passed the cap but not
	// minted — two drives of one owner's workspaces both parked here is
	// §1.3.1's overshoot, which the flat policy's owner lock closes.
	if s.failpoint != nil {
		if ferr := s.failpoint(fpClaimPostCensus); ferr != nil {
			return nil, "", projectID, ferr
		}
	}

	// The escalation check rides the same transaction: the (N+1)th claim
	// attempt (pre-increment attempts >= N) grants nothing — the task
	// lands pending_input/escalated instead (§4.4). No lease, no token,
	// no spawn; attempts stay at N.
	// A re-queued candidate is exempt, exactly as in TaskStart: its claim
	// consumes no attempt, and the review-round cap (requeue.go) bounds
	// its loop — the attempts cap must not end a review loop.
	if !requeued && attempts >= s.cfg.AttemptsCap {
		claim, status, err := s.escalateAtCapTx(ctx, tx, projectID, taskID, attempts)
		if err != nil {
			return nil, "", "", err
		}
		return claim, status, projectID, nil
	}

	cp, evt, err := s.grantCandidateTx(ctx, tx, taskID, workerID, requeued, targetWS, implementer)
	if err != nil {
		return nil, "", "", err
	}
	if cp == nil {
		return nil, "project_empty", projectID, nil
	}
	c := *cp
	// The tail publish is VARIADIC: the quota eviction's audit event (a
	// sibling write in this same transaction — the eviction ran in the
	// fleet-locked window above) rides the ONE commit, the eviction's
	// first. Never a mid-flow commit closing the tx under the mint's
	// remaining writes (the "tx is closed" class the first draft
	// shipped).
	pending := []Event{evt}
	if evicted.id != "" {
		pending = append([]Event{quotaEvt}, pending...)
	}
	if err := s.commitPublishing(ctx, tx, pending...); err != nil {
		return nil, "", "", err
	}
	// The counter + the operator WARN: AT THE COMMIT SITE (the
	// quiet-gate churn rule — an eviction a later quiet gate rolled
	// back must never have ticked the surface).
	if evicted.id != "" {
		quotaEvictions.Inc()
		slog.WarnContext(ctx, "board: worker quota eviction — the oldest surplus worker released (dispatch never blocks)",
			"task_id", evicted.id, "short_id", evicted.shortID, "project_id", evicted.project,
			"assignee", evicted.assignee, "attempts", evicted.attempts)
		// The M1 archive intent (post-commit, best-effort — the depose
		// shape): the evicted session's pod-side resources release; the
		// RC6 sweep picks up a missed archive.
		s.archiveSessions(ctx, []sessionArchive{{
			taskID: evicted.id, taskShort: evicted.shortID, projectID: evicted.project,
			session: evicted.assignee, attempts: int(evicted.attempts), reason: ArchiveReasonQuota,
		}})
	}

	// R9 fresh-per-task: claim-then-spawn, AFTER commit (or, for a
	// re-queued row with affinity, the re-dispatch to its previous
	// implementer). A spawn failure never revokes the claim — the
	// lease-lapse path heals.
	s.dispatchClaim(ctx, &c, c.Assignee)
	c.Task = s.mustTask(ctx, taskID)
	return &c, "granted", c.ProjectID, nil
}

// escalateAtCapTx is the claim's exhaustion arm (pre-increment attempts
// >= AttemptsCap): salvage-depose or the failed terminal. It COMMITS
// the caller's transaction on both arms (status escalated), or returns
// project_empty when the candidate raced away.
func (s *Service) escalateAtCapTx(ctx context.Context, tx pgx.Tx, projectID, taskID string, attempts int) (*Claim, string, error) {
	sysActor := Actor{Kind: ActorSystem, Surface: "engine"}
	// Salvage-prefer terminal (§5.2): before the failed terminal,
	// consult the seam under the row lock — differing salvage facts
	// depose-with-salvage (S5 pointer + rearm posture + backoff
	// cooldown) instead of failing. Inert source / no signals /
	// identical facts (the loop bound) ⇒ today's terminal below,
	// byte-identical.
	cur, err := s.store.taskForUpdate(ctx, tx, taskID)
	if err != nil {
		return nil, "", err
	}
	deposed, deposeEvt, deposedSession, err := s.salvageDeposeAtCap(ctx, tx, projectID, cur, attempts)
	if err != nil {
		return nil, "", err
	}
	if deposed {
		if err := s.commitPublishing(ctx, tx, deposeEvt); err != nil {
			return nil, "", err
		}
		// The DEPOSED directive rides the existing depose sender
		// seam (best-effort, post-commit; the exhaustion row is
		// typically identity-less — the reclaims cleared it — so
		// this fires only when a last implementer survives).
		s.deliverDeposedDirective(ctx, projectID, taskID, cur.ShortID, deposedSession)
		// The re-pooled row is claimable behind its cooldown: feed
		// the dispatch drive.
		s.pokeDrive(projectID)
		return &Claim{TaskID: taskID, Escalated: true, Task: s.mustTask(ctx, taskID)}, "escalated", nil
	}
	// #1813 (r10): the escalation writes NO overlay. The invariant
	// last_attempt_failed == (failure_count > 0) is owned by rc1's
	// reclaims and the reset sites alone — a marker SET here is
	// provably a no-op (it can never flip the invariant), and
	// stamping last_failure_at would REPLACE the reclaim's real
	// failure moment with the escalation one. The exhaustion signal
	// is pending_origin='escalated' + attempts at cap (+ the
	// exhausted=true audit event below). 000050: the STAGE is
	// 'failed' — the failure terminus, never a pending_input
	// costume.
	tag, err := tx.Exec(ctx, `
		UPDATE tasks SET stage='failed', stage_entered_at=now(),
			pending_origin='escalated', pending_input=false, wait_on=NULL, wait_reason=NULL
		WHERE id=$1 AND stage='backlog'`, taskID)
	if err != nil {
		return nil, "", err
	}
	if tag.RowsAffected() == 0 {
		return nil, "project_empty", nil // raced away: retry
	}
	if err := writeTransition(ctx, txQ{tx}, taskID, StageBacklog, StageFailed, "", sysActor); err != nil {
		return nil, "", err
	}
	evt, err := recordEventTx(ctx, tx, projectID, engineEventID("escalate", taskID, attempts), "escalate",
		"task", taskID, sysActor,
		map[string]any{"task_id": taskID, "attempts": attempts, "exhausted": true, "stage": StageBacklog})
	if err != nil {
		return nil, "", err
	}
	if err := s.commitPublishing(ctx, tx, evt); err != nil {
		return nil, "", err
	}
	// #2265 M1: the exhaustion arm's post-commit drain — same as
	// TaskStart's (the pre-update cur was locked above; the
	// deposed-salvage arm re-pools instead, its session riding the
	// DEPOSED directive).
	s.archiveSessions(ctx, s.terminalArchiveCandidates(cur, ArchiveReasonExhausted))
	return &Claim{TaskID: taskID, Escalated: true, Task: s.mustTask(ctx, taskID)}, "escalated", nil
}

// grantCandidateTx mints the drive's claim on the locked candidate
// (claimMintSQL — attempts' ONE increment site on the claim path) and
// records its event. A nil claim is the raced-away candidate
// (project_empty). The returned claim's Assignee is the implementer
// affinity of a re-queued row ("" = stamped at spawn); the caller passes
// it to dispatchClaim after commit.
func (s *Service) grantCandidateTx(ctx context.Context, tx pgx.Tx, taskID, workerID string, requeued bool, targetWS, implementer string) (*Claim, Event, error) {
	sysActor := Actor{Kind: ActorSystem, Surface: "engine"}
	// The grant: one statement, one arbiter (D8-class) — claimMintSQL,
	// attempts' ONE increment site. The assignee is NULL at claim time —
	// the fresh session's identity is minted at SPAWN (ruling R9 + design
	// §4.4); the spawn stamps it and re-arms the lease from stamp time,
	// so spawn latency never burns the worker's lease window (r1-C4). A
	// re-queued row with implementer affinity is the one exception: the
	// previous implementer is stamped in the mint and re-dispatched.
	var affinity string
	if requeued && s.implementerAffinity(ctx, txQ{tx}, targetWS, implementer) {
		affinity = implementer
	}
	var c Claim
	var lease time.Time
	var attemptsDone, roundsDone int
	if err := tx.QueryRow(ctx, claimMintSQL,
		taskID, s.cfg.LeaseDuration.Seconds(), nilIfEmpty(affinity)).
		Scan(&c.TaskID, &c.ShortID, &c.ProjectID, &c.EpicID, &c.ClaimToken, &c.WorkspaceID, &lease, &attemptsDone, &roundsDone); err != nil {
		if err == pgx.ErrNoRows {
			// The claim-time stage re-check (the 2026-12-14 dispatch-race
			// finding): a DONE/FAILED row never mints a worker, however
			// fresh the queue entry. The candidate SELECT's FOR UPDATE
			// row lock already serializes this window (structurally the
			// predicate cannot miss in one transaction); the explicit
			// stage predicate makes the invariant true BY PREDICATE, and
			// a miss is the escalation arm's own raced-away shape: quiet
			// retry, never an error, never a mint on a terminal row.
			return nil, Event{}, nil
		}
		return nil, Event{}, err
	}
	c.LeaseExpiresAt = lease
	c.Assignee = affinity // "" = stamped at spawn

	// DRR: unit cost per claim keeps vft globally comparable (it is simply
	// claims served); the deficit consumes the round allowance.
	if _, err := tx.Exec(ctx, `
		UPDATE epics SET vft = vft + 1, deficit = deficit + 1
		WHERE id = (SELECT epic_id FROM tasks WHERE id=$1)`, taskID); err != nil {
		return nil, Event{}, err
	}
	if err := writeTransition(ctx, txQ{tx}, taskID, StageBacklog, StageInProgress, "", sysActor); err != nil {
		return nil, Event{}, err
	}
	evt, err := recordEventTx(ctx, tx, c.ProjectID, claimEventID("claim", taskID, attemptsDone, roundsDone, requeued), "claim",
		"task", taskID, sysActor, withClaimNote(map[string]any{"task_id": taskID, "worker": workerID, "attempts": attemptsDone}, requeued, affinity))
	if err != nil {
		return nil, Event{}, err
	}
	return &c, evt, nil
}

// queuedSQL is design 0082 §4.4.4's queued-first read: the project's
// oldest queued row (a denied re-admission keeping its token and
// session), served ahead of the backlog FIFO.
const queuedSQL = `
	SELECT t.id, t.claim_token::text FROM tasks t
	WHERE t.project_id = $1::uuid AND t.claim_admission = 'queued'
	  AND t.claim_token IS NOT NULL AND NOT t.paused
	ORDER BY t.admission_queued_at, t.id
	LIMIT 1 FOR UPDATE OF t SKIP LOCKED`

// regrantSQL is the queued row's admission: a GRANT, not a mint — no new
// token, attempts unchanged; the park clears and the lease re-arms (the
// drive delivers RESUME to the same session post-commit).
const regrantSQL = `
	UPDATE tasks SET claim_admission='admitted', admission_queued_at=NULL,
		pending_input=false, pending_origin=NULL, wait_on=NULL, wait_reason=NULL,
		nudge_id=NULL, nudged_at=NULL,
		lease_expires_at=now()+make_interval(secs=>$3::float8), last_progress_at=now(), updated_at=now()
	WHERE id=$1 AND claim_admission='queued' AND claim_token=$2::uuid
	RETURNING COALESCE(short_id,''), project_id, epic_id`

type projectClaimResult struct {
	status  string // granted | regranted | escalated | project_empty | fleet_busy
	claim   *Claim
	events  []Event
	evicted quotaEviction
}

// claimInProject is the flat drive's per-project mint (design 0082
// §4.4.4), called only after Admit allowed it: workspace lock → queued
// rows first → candidate → escalation (commits, never with an eviction)
// → the 12-21 eviction on the single census (SKIP LOCKED victims) →
// grant. It takes a project and its workspace, never an owner. granted
// and regranted leave the commit to the caller (events carries the
// eviction's and the mint's audit events, the eviction's first).
func (s *Service) claimInProject(ctx context.Context, tx pgx.Tx, projectID, workspaceID, workerID string) (projectClaimResult, error) {
	if err := s.workspaceFleetLock(ctx, tx, workspaceID); err != nil {
		return projectClaimResult{}, err
	}
	var out projectClaimResult
	evict := func() (bool, error) {
		// The single census' fleet count, re-read under the workspace lock.
		v, evt, busy, err := s.evictSeatHolderTx(ctx, tx, workspaceID)
		if err != nil || busy {
			return busy, err
		}
		if v.id != "" {
			out.evicted = v
			out.events = append(out.events, evt)
		}
		return false, nil
	}

	var qid, qtoken string
	err := tx.QueryRow(ctx, queuedSQL, projectID).Scan(&qid, &qtoken)
	switch {
	case err == nil:
		if busy, err := evict(); err != nil || busy {
			if busy {
				return projectClaimResult{status: "fleet_busy"}, nil
			}
			return projectClaimResult{}, err
		}
		c := &Claim{TaskID: qid, ClaimToken: qtoken, WorkspaceID: workspaceID}
		if err := tx.QueryRow(ctx, regrantSQL, qid, qtoken, s.cfg.LeaseDuration.Seconds()).Scan(&c.ShortID, &c.ProjectID, &c.EpicID); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return projectClaimResult{status: "project_empty"}, nil
			}
			return projectClaimResult{}, err
		}
		evt, err := recordEventTx(ctx, tx, projectID, "engine:admission_regrant:"+qid+":"+uuidNew(), "admission_regrant",
			"task", qid, Actor{Kind: ActorSystem, Surface: "engine"},
			map[string]any{"task_id": qid, "note": "the queued row was admitted — same token, same session; RESUME follows"})
		if err != nil {
			return projectClaimResult{}, err
		}
		out.events = append(out.events, evt)
		out.status, out.claim = "regranted", c
		return out, nil
	case !errors.Is(err, pgx.ErrNoRows):
		return projectClaimResult{}, err
	}

	var taskID, implementer string
	var attempts int
	var requeued bool
	if err := tx.QueryRow(ctx, candidateSQL, projectID).Scan(&taskID, &attempts, &requeued, &implementer); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return projectClaimResult{status: "project_empty"}, nil
		}
		return projectClaimResult{}, err
	}
	// A re-queued candidate is exempt from the attempts cap (claimOnce's
	// rule): the review-round cap bounds its loop.
	if !requeued && attempts >= s.cfg.AttemptsCap {
		// MF-E: the escalation commits with NO eviction in its tx.
		c, status, err := s.escalateAtCapTx(ctx, tx, projectID, taskID, attempts)
		if err != nil {
			return projectClaimResult{}, err
		}
		return projectClaimResult{status: status, claim: c}, nil
	}
	if busy, err := evict(); err != nil || busy {
		if busy {
			return projectClaimResult{status: "fleet_busy"}, nil
		}
		return projectClaimResult{}, err
	}
	c, evt, err := s.grantCandidateTx(ctx, tx, taskID, workerID, requeued, workspaceID, implementer)
	if err != nil {
		return projectClaimResult{}, err
	}
	if c == nil {
		return projectClaimResult{status: "project_empty"}, nil
	}
	out.events = append(out.events, evt)
	out.status, out.claim = "granted", c
	return out, nil
}

// resetDeficits rolls the DRR round over: one project (project-level
// rollover) or every active project in the caller's scope
// (dispatcher-level).
func (s *Service) resetDeficits(ctx context.Context, projectID *string, workspaceID string) error {
	if projectID != nil {
		_, err := s.q().Exec(ctx, `UPDATE epics SET deficit=0 WHERE project_id=$1 AND deficit > 0`, *projectID)
		return err
	}
	_, err := s.q().Exec(ctx, `
		UPDATE epics e SET deficit=0 FROM projects p
		WHERE e.project_id=p.id AND e.deficit > 0
		  AND p.target_workspace_id=$1::uuid AND p.status='active'`, workspaceID)
	return err
}

// atQuotaCandidatesExist reports whether epics at their round quota still
// hold claimable candidates in the caller's scope (the dispatcher-level
// rollover precondition).
func (s *Service) atQuotaCandidatesExist(ctx context.Context, workspaceID string) (bool, error) {
	var exists bool
	err := s.q().QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM epics e
			JOIN projects p ON p.id = e.project_id
			JOIN tasks t ON t.epic_id = e.id
			WHERE p.target_workspace_id = $1::uuid AND p.status='active'
			  AND e.status='active' AND e.deficit >= e.quantum
			  AND t.kind='story'
			  AND t.stage='backlog' AND NOT t.is_blocked
			  AND (t.cooldown_until IS NULL OR t.cooldown_until < now()))`, workspaceID).Scan(&exists)
	return exists, err
}

// spawnAfter invokes the fresh-worker seam and records the spawned session
// as the assignee (guarded: a concurrently reclaimed row drops the spawn).
func (s *Service) spawnAfter(ctx context.Context, claim *Claim) {
	if s.spawner == nil {
		return
	}
	// The mint sites invoke spawnAfter BEFORE they load the echo's task
	// copy (the #1922 round-2 ordering: the echo reloads AFTER the
	// spawn launch so a sync/fast spawner's stamp rides the echo) — so
	// the claim arrives here with Task nil. EVERY best-effort read
	// below wants the task row: the salvage pointer (the row's
	// salvage column — the claimSalvage query becomes the nil-Task
	// fallback only), the persona, and the model attach's
	// claimModelFor (whose claim.Task == nil guard is what silently
	// attached NOTHING at every mint before this heal — the
	// acceptance lane's end-to-end family, TestModelHierarchyEndToEnd,
	// caught the dead-on-arrival attach; fix-forward, this lane's
	// finding against the application story recorded in worklog
	// NNNN_). The echo reload after spawnAfter returns is untouched
	// (the spawn stamp still lands on the echo). A failed resolve
	// degrades LOUD but not fatal (the projectFor/claimSalvage
	// convention): nil + WARN — the salvage falls back to its own
	// query, the persona to the default charter, the attach to the
	// byte-identical (model-less) dispatch; the read edge may still
	// render a resolved model, so the warn is the ONLY runtime signal
	// of the mismatch — never silent.
	if claim.Task == nil && claim.TaskID != "" {
		claim.Task = s.mustTask(ctx, claim.TaskID)
		if claim.Task == nil {
			slog.WarnContext(ctx, "board: spawn task resolve failed (model attach degraded)",
				"task", claim.TaskID, "workspace", claim.WorkspaceID)
		}
	}
	// #1832 item 5 (2/2): the verdict chain rides EVERY spawn — the
	// next claimant after a fail-bounce (whichever path minted the
	// claim: grant, manual start, or re-arm) sees every prior verdict
	// + findings in its charter (iteration history, never a failure
	// count).
	if len(claim.VerdictChain) == 0 {
		claim.VerdictChain = s.claimVerdictChain(ctx, claim.ProjectID, claim.TaskID)
	}
	// S5 (the DEPOSED directive): the salvage pointer rides EVERY
	// spawn the same way — the next claimant after a deposed lapse
	// inherits the recorded handoff (branch/PR/state) in its charter,
	// never a cold restart. Best-effort read; a failure degrades to a
	// pointer-less charter, never a failed spawn. With the heal above,
	// the row is loaded here: the row's salvage column IS the answer
	// (a nil Task.Salvage on a salvage-less row is the same empty
	// outcome the claimSalvage re-read would return — assigning it
	// keeps claimSalvage the TRUE nil-Task fallback; the salvage
	// block's own read is replaced one-for-one by the heal's row
	// load above, while the attach's resolution queries are newly
	// live — the normal spawn costs the same or more queries than
	// main, never fewer).
	if claim.Salvage == nil {
		if claim.Task != nil {
			claim.Salvage = claim.Task.Salvage
		} else {
			claim.Salvage = s.claimSalvage(ctx, claim.TaskID)
		}
	}
	// Stage-persona claim-then-spawn: a grant lands the row in
	// in_progress — the implementer persona (when configured) rides
	// the charter. nil (the default config) leaves the charter
	// byte-identical.
	if claim.Stage == "" {
		claim.Stage = StageInProgress
	}
	if claim.Persona == nil {
		if p := s.projectFor(ctx, claim.ProjectID); p != nil {
			claim.Persona = s.stagePersona(ctx, p, claim.Stage)
		}
	}
	// The model attach (design 0077 §5.1 step 1): the resolved story
	// model rides the claim into the dispatch — best-effort like the
	// persona attach (a resolution failure degrades to nil + warn, never
	// a failed spawn; the lease ladder owns convergence). nil =
	// byte-identical dispatch (the Persona nullability discipline); the
	// pair (ref, source) describes the APPLIED model only — the stale
	// fallback lands (nil, "") with the claimModelFor WARN naming the
	// stale ref and the story.
	claim.Model, claim.ModelSource = s.claimModelFor(ctx, claim)
	if s.asyncSpawn {
		go func() { //nolint:gosec,contextcheck // G118/contextcheck: deliberate — the production spawn (pod activation + agentd charter dispatch) outlives the request/sweep context by design; lost races self-heal via lease lapse
			sctx := context.Background()
			s.spawnSync(sctx, claim)
		}()
		return
	}
	s.spawnSync(ctx, claim)
}

// projectFor resolves a project row (nil on any failure — the persona
// attach is best-effort; a failure degrades to the default worker
// charter, never a failed spawn, WITH a warn line so the degradation
// is observable).
func (s *Service) projectFor(ctx context.Context, projectID string) *Project {
	return s.projectForQ(ctx, s.q(), projectID)
}

// projectForQ is projectFor over an explicit Queryer. A caller holding
// a board-pool transaction passes txQ{tx}: resolving over s.q() there
// takes a SECOND connection from the same pool (the #2535 class;
// mintWrapUpTx was the remaining live instance, found by
// pkg/lint/txacquire).
func (s *Service) projectForQ(ctx context.Context, q Queryer, projectID string) *Project {
	p, err := s.store.resolveProject(ctx, q, "", projectID)
	if err != nil {
		slog.WarnContext(ctx, "board: project resolve failed — persona resolution degrades to the default charter",
			"project_id", projectID, "err", err.Error())
		return nil
	}
	return p
}

func (s *Service) spawnSync(ctx context.Context, claim *Claim) {
	// The freeze's spawn belt (suspend.go): NEVER deliver a spawn into a
	// suspended workspace — the production spawner's activator patches
	// spec.suspend=false (EnsureActive), so delivering would auto-RESUME
	// the workspace the platform suspended. This is the single delivery
	// choke point every spawn rides (claim spawns, persona re-arm,
	// RC2's closed-unmerged re-entry, the bounce fallback): the claim
	// gates upstream refuse most suspended-workspace mints already, and
	// this belt catches the rest plus the suspend-lands-mid-mint race.
	// The skipped claim is NOT lost: while suspended the freeze renews
	// it; after resume it converges through the ordinary machinery (a
	// served claim proceeds; a workerless one lapses once through the
	// ladder and the drive re-feeds it).
	if s.workspaceSuspended(ctx, claim.WorkspaceID) {
		slog.WarnContext(ctx, "board: spawn skipped — target workspace is suspended (the freeze holds the claim; converges after resume)",
			"task_id", claim.TaskID, "workspace_id", claim.WorkspaceID)
		return
	}
	sessionID, err := s.spawner(ctx, claim)
	if err != nil {
		// A typed REFUSAL (tsk-cloven-loggia-thirsts: the pod's model
		// pre-flight refused the spawn — the model leg does not route)
		// gets its own line: the config defect is named, the story's
		// wait_reason dresses it, and the failed-fire event classifies
		// the episode spawn_refused. The claim still sits (the ladder
		// owns convergence) — a refusal is cheap and now loud; the
		// incident's shape (born-doomed sessions minted silently) is
		// gone.
		var refused *SpawnRefusedError
		if errors.As(err, &refused) {
			slog.WarnContext(ctx, "board: spawn REFUSED by the pod's model pre-flight — no worker session minted; fix the workspace model selection",
				"task_id", claim.TaskID, "refusal_code", refused.Code, "detail", refused.Detail)
		}
		slog.WarnContext(ctx, "board: worker spawn failed — lease lapse heals",
			"task_id", claim.TaskID, "err", err.Error())
		// #2124: the boot death leaves a failed-fire EVENT (idempotent
		// per claim episode) — a record, never a state change; the
		// claim still sits and the ladder still owns convergence.
		s.recordSpawnFailureImmediate(ctx, claim, err)
		return
	}
	if sessionID == "" {
		return
	}
	stage := claim.Stage
	if stage == "" {
		stage = StageInProgress
	}
	// RC-B S1: the stamp write is a RETRYING, OBSERVED write — a
	// transient DB failure no longer silently loses the assignee
	// identity (writeAssigneeStamp retries with backoff, emits
	// stamp_lag, and fails LOUD on every attempt). landed=false means
	// the guard lost the race (the claim moved while the spawn was in
	// flight) OR retries exhausted — the back-fill belt (Heartbeat's
	// claim-evidence re-stamp) owns the lost-stamp recovery.
	if !s.writeAssigneeStamp(ctx, claim, sessionID, stage) {
		// The guarded stamp lost the race (deleted, lapsed, or
		// re-claimed while the spawn was in flight): the just-spawned
		// session holds a dead charter — abort it (the merged design's
		// spawn-stamp guard; the same interrupt seam as
		// delete/reclaim). A retried-out write ALSO lands here: the
		// session runs un-stamped until the claim's next evidence
		// back-fills — aborting would kill a live worker over a stamp
		// it never asked to lose, so the abort stays gated on the
		// claim having actually moved.
		if s.claimStillLive(ctx, claim.TaskID, claim.ClaimToken) {
			slog.WarnContext(ctx, "board: assignee stamp did not land but the claim is live — running un-stamped until back-fill (the next claim evidence re-stamps)",
				"task_id", claim.TaskID, "session_id", sessionID)
			return
		}
		if s.aborter != nil {
			_ = s.aborter(ctx, claim.TaskID, sessionID)
		}
		return
	}
	claim.Assignee = sessionID
}

// claimStillLive re-checks the spawn-stamp guard's loss: whether the
// claim token still arbitrates the row. A stamp write that exhausted
// retries on a STILL-LIVE claim leaves the worker running (the
// back-fill heals); a stamp that lost the RACE (token moved) aborts
// the dead charter. A query ERROR answers true (live): the DB that
// just ate four stamp attempts cannot arbitrate an abort either — the
// safe direction is a running worker healed by back-fill, never a
// live worker killed on an unanswerable question.
func (s *Service) claimStillLive(ctx context.Context, taskID, token string) bool {
	var n int
	// The fault seam (kill-pins): an armed failpoint fails the re-check
	// like a DB error — the b1a73e79c regression (error → LIVE, never
	// an abort on an unanswerable question) is pinnable only through
	// an injectable error on exactly this query.
	if s.failpoint != nil {
		if ferr := s.failpoint("stamp.liveness_recheck"); ferr != nil {
			slog.WarnContext(ctx, "board: spawn-stamp liveness re-check unreadable — treating the claim as live (no abort on an unanswerable question)",
				"task_id", taskID, "err", ferr.Error())
			return true
		}
	}
	if err := s.q().QueryRow(ctx,
		`SELECT count(*) FROM tasks WHERE id=$1 AND claim_token=$2`, taskID, token).Scan(&n); err != nil {
		slog.WarnContext(ctx, "board: spawn-stamp liveness re-check unreadable — treating the claim as live (no abort on an unanswerable question)",
			"task_id", taskID, "err", err.Error())
		return true
	}
	return n > 0
}

// WithAsyncSpawn installs the production spawn mode: pod activation +
// agentd charter dispatch outlive the claim transaction, so the spawn
// runs on its own goroutine and the guarded stamp (identity + lease
// re-arm) lands when the session id exists. Until then the interim state
// is design-shaped (assignee NULL, lease from claim); a spawn that never
// returns heals by ordinary lease lapse (r1-C2/C4 wiring).
func WithAsyncSpawn() Option {
	return func(s *Service) { s.asyncSpawn = true }
}

// spawnFor delivers a re-claim token to a FRESH worker (the merged
// design's re-spawn semantics): builds the claim envelope from the row
// and rides the same guarded spawn-stamp as the initial claim. For a
// row in a persona-bearing stage the envelope resolves that stage's
// persona (the bounce's fresh implementer, the in_review persona
// worker); a row in a NON-worker stage (in_review without a persona)
// spawns nothing — never a mischartered session on a stage the config
// no longer covers (the token's lease lapse + the reconciler's
// convergence own the row).
func (s *Service) spawnFor(ctx context.Context, taskID, token string) {
	if s.spawner == nil {
		return
	}
	t := s.mustTask(ctx, taskID)
	if t == nil || t.ClaimToken != token || t.Stage == StageDone || t.Stage == StageBacklog || t.Stage == StageFailed || t.PendingInput {
		return // 000050: failed has no worker to spawn; a flagged row's worker is suspended, never replaced
	}
	p := s.projectFor(ctx, t.ProjectID)
	if p == nil {
		return
	}
	var persona *PersonaConfig
	if t.Kind == TaskKindWrapup {
		// §7: a wrap-up row's claim is the WRAP-UP REVIEWER's — resolved
		// before (and regardless of) the stage-persona branch. Unresolved
		// → no spawn (nil return): the reconciler's in_review re-claim
		// pass re-mints the claim once the role resolves again (D3).
		persona = s.wrapUpReviewerForProject(ctx, p)
		if persona == nil {
			return
		}
	} else if t.Stage != StageInProgress {
		// A non-worker stage spawns ONLY under a resolved persona.
		persona = s.stagePersona(ctx, p, t.Stage)
		if persona == nil {
			return
		}
	} else {
		persona = s.stagePersona(ctx, p, StageInProgress)
	}
	c := &Claim{
		TaskID: t.ID, ShortID: t.ShortID, ProjectID: t.ProjectID, EpicID: t.EpicID,
		WorkspaceID: s.projectWorkspace(ctx, t.ProjectID),
		ClaimToken:  token, Task: t, Persona: persona, Stage: t.Stage,
	}
	// #1832 item 5 (2/2): the verdict chain rides the re-arm's charter
	// too (the bounced assignee is the FIRST to see the findings).
	c.VerdictChain = s.claimVerdictChain(ctx, t.ProjectID, t.ID)
	// S5: the salvage pointer rides the re-fed spawn too (mustTask
	// already loaded it onto t; the inherit-not-restart contract holds
	// on every claim path).
	c.Salvage = t.Salvage
	// The model attach (design 0077 §5.1 step 1) — the PERSONA lane.
	// spawnAfter carries the same attach for the worker lane; this lane
	// was born without it, so every persona dispatch (in_review entry,
	// reconciler re-arm, wrap-up reviewer) rode NO model key and the
	// harness default applied — on a relay pod that is
	// opencode-relay/big-pickle, whose exhausted free tier 429'd each
	// reviewer's first turn while the reclaim loop burned the attempts
	// into the failure terminus (the 2026-12-21 live exercise). Same
	// contract as spawnAfter: best-effort — a stale ref degrades to nil
	// + the claimModelFor WARN (never a failed spawn), an empty chain
	// dispatches model-less (the honest-absence arm, byte-identical).
	c.Model, c.ModelSource = s.claimModelFor(ctx, c)
	if s.asyncSpawn {
		go func() { //nolint:gosec,contextcheck // G118/contextcheck: deliberate — delivery outlives the caller's context (same rationale as the claim spawn); failures heal by lease lapse
			sctx := context.Background()
			s.spawnSync(sctx, c)
		}()
		return
	}
	s.spawnSync(ctx, c)
}

// projectWorkspace resolves a project's target workspace id.
func (s *Service) projectWorkspace(ctx context.Context, projectID string) string {
	var ws string
	_ = s.q().QueryRow(ctx, `SELECT target_workspace_id::text FROM projects WHERE id=$1`, projectID).Scan(&ws)
	return ws
}

// DriveProject drives claims for ONE project (the event-driven half of
// the §4.4 dispatch drive: activate/create/unblock events enqueue a drive
// of the affected project; the reconciler sweep is the backstop). The
// workspace binding is engine-side — from the project row (merged doc).
func (s *Service) DriveProject(ctx context.Context, projectID string) (int, error) {
	if s.flatAdmission(ctx) {
		// design 0082 §4.4.5: the project maps to its owner and the
		// owner-keyed drive hands the freed seat out (admitctl.go).
		return s.driveProjectFlat(ctx, projectID)
	}
	ws := s.projectWorkspace(ctx, projectID)
	if ws == "" {
		return 0, nil
	}
	granted := 0
	for granted < 64 {
		c, err := s.ClaimNext(ctx, "dispatch:"+ws, ws)
		if err != nil {
			if err == ErrNoCandidate {
				break
			}
			return granted, err
		}
		if c.Escalated {
			continue
		}
		if c.ProjectID != projectID {
			break // fairness served a sibling project first: done here
		}
		granted++
	}
	return granted, nil
}

// WithDriveQueue installs the event-driven drive hook (the app's consumer
// goroutine): work-becoming-ready actions drop the affected project id
// here after commit.
func WithDriveQueue(ch chan<- string) Option {
	return func(s *Service) { s.driveQueue = ch }
}

func (s *Service) pokeDrive(projectID string) {
	if s.driveQueue == nil {
		return
	}
	select {
	case s.driveQueue <- projectID:
	default: // coalesced: the sweep backstop re-drives regardless
	}
}

func (s *Service) mustTask(ctx context.Context, taskID string) *Task {
	t, err := s.store.resolveTask(ctx, s.q(), "", taskID)
	if err != nil {
		return nil
	}
	return t
}

func itoa(n int) string { return strconv.Itoa(n) }
