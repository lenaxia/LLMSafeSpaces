// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package board

import (
	"context"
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
// slot count is read under the project row lock so concurrent claimers
// serialize; the slot_cooldown predicate pauses throttled projects.
// #1747: p.paused parks every task under the project (query scoping —
// the pause lever's claim-side predicate).
// eligibleProjectsSQL locks the first eligible project. The unified
// claim predicate (SprintBoard.tla: EngineClaim == Reclaim — one code
// path, one guard set, #2245's class): an UNCLAIMED eligible story is
// ready regardless of backlog vs in_progress — a bounced row (the
// bounce exit clears its claim and nothing else) is served by the same
// sweep that serves backlog. Claimed in_progress rows are NOT ready
// (the token IS the claim) and hold a worker slot; an unclaimed
// in_progress row holds none (a slot is an in-flight CLAIM, not a
// stage — stage-based counting would let a bounced row starve its own
// re-claim at worker_slots=1).
const eligibleProjectsSQL = `
	SELECT p.id FROM projects p
	WHERE p.status = 'active'
	  AND NOT p.paused
	  AND p.target_workspace_id = $1::uuid
	  AND (p.slot_cooldown_until IS NULL OR p.slot_cooldown_until < now())
	  AND (SELECT count(*) FROM tasks t2
	       WHERE t2.project_id = p.id AND t2.stage = 'in_progress'
	         AND t2.claim_token IS NOT NULL) < p.worker_slots
	  AND EXISTS (SELECT 1 FROM tasks t3 JOIN epics e3 ON e3.id = t3.epic_id
	              WHERE t3.project_id = p.id AND e3.status = 'active'
	                AND e3.deficit < e3.quantum
	                AND t3.kind = 'story'
	                AND t3.stage IN ('backlog', 'in_progress') AND t3.claim_token IS NULL
	                AND NOT t3.is_blocked AND NOT t3.paused AND NOT t3.pending_input
	                AND (t3.cooldown_until IS NULL OR t3.cooldown_until < now()))
	ORDER BY (SELECT min(e.vft) FROM epics e WHERE e.project_id = p.id AND e.status = 'active'
	          AND e.deficit < e.quantum
	          AND EXISTS (SELECT 1 FROM tasks t4 WHERE t4.epic_id = e.id
	                      AND t4.kind = 'story'
	                      AND t4.stage IN ('backlog', 'in_progress') AND t4.claim_token IS NULL
	                      AND NOT t4.is_blocked AND NOT t4.paused AND NOT t4.pending_input
	                      AND (t4.cooldown_until IS NULL OR t4.cooldown_until < now()))), p.id
	FOR UPDATE OF p SKIP LOCKED LIMIT 1`

// candidateSQL picks the ready-set winner in the locked project.
//
// THE UNIFIED CLAIM PREDICATE (SprintBoard.tla: EngineClaim ≡ Reclaim
// — the model proved the two actions structurally identical, so the
// production claiming code is ONE path): the ready set is every
// UNCLAIMED eligible story, backlog OR in_progress. A backlog row is a
// fresh story; an in_progress row with no claim is a bounced one (the
// bounce exit clears the claim and lets the sweep pick it up). Both
// get the fresh token, the SAME guards here and in claimOnce (the
// escalation cap, the DRR quota, the concurrency caps, pressure,
// suspension, FIFO), and the same post-commit delivery. The re-claim
// arm's specifics ride the grant statement and its inputs: no
// attempts increment (a bounce is an iteration, never an attempt —
// #1832), no stage transition row (already in_progress), and the
// recorded implementer feeds the #1959 re-dispatch consult.
//
// CLAIM ORDER LIVES HERE — THE ONE PLACE (#1747 final ruling): claim
// order is deterministic FIFO (creation order) over the ready set, the
// ONLY ordering rule. No priority field, no position field, no ordering
// tool exists; a future ordering lever changes this ORDER BY alone. The
// DRR predicates (deficit < quantum; the project's min-vft selection
// above) are engine-internal EPIC fairness, not an ordering lever.
// Paused rows (task-level) never qualify; the epic must be active and
// the project unpaused. kind='story' only (§7): wrap-up rows are
// engine-driven claims, NEVER served to worker spawns.
const candidateSQL = `
	SELECT t.id, t.attempts, t.stage, COALESCE(t.implementer_session, '') FROM tasks t
	JOIN epics e ON e.id = t.epic_id AND e.status = 'active'
	WHERE t.project_id = $1::uuid
	  AND t.kind = 'story'
	  AND t.stage IN ('backlog', 'in_progress') AND t.claim_token IS NULL
	  AND NOT t.is_blocked AND NOT t.paused
	  AND NOT t.pending_input
	  AND (t.cooldown_until IS NULL OR t.cooldown_until < now())
	  AND e.deficit < e.quantum
	ORDER BY t.created_at ASC, t.id ASC
	LIMIT 1 FOR UPDATE OF t SKIP LOCKED`

// ClaimNext is the dispatch-engine entry (worker surface; engine-internal
// per ruling R9 — the dispatch path claims-then-spawns). Caller-workspace
// binding is structural: a worker only ever claims projects whose target
// workspace IS its own. Returns a claim with a nil Task on an empty sweep
// — a normal outcome, not an error condition.
func (s *Service) ClaimNext(ctx context.Context, workerID, workspaceID string) (*Claim, error) {
	for round := 0; round < 2; round++ {
		claim, status, projectID, err := s.claimOnce(ctx, workerID, workspaceID)
		if err != nil {
			return nil, err
		}
		switch status {
		case "granted", "escalated":
			return claim, nil
		case "capped", "pressured", "suspended":
			// #1747 backpressure + the suspension freeze: the quiet
			// gates — the row stays ready, the sweep retries; reads
			// carry the informational note.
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
	t, err := s.store.resolveTask(ctx, s.q(), "", pick(taskID, shortIDOrID))
	if err != nil {
		return nil, err
	}
	// §7 carve-out: wrap-up rows are engine-driven claims (the reviewer
	// persona's mint + the reconciler's re-claim pass own their whole
	// lifecycle) — a manual worker dispatch on one is never legal.
	if t.Kind == TaskKindWrapup {
		return nil, &GuardError{Code: GuardInput, Detail: "task_start refuses wrap-up rows — engine-driven review claims, never worker dispatches (epic wrap-up review §7)"}
	}
	p, err := s.store.resolveProject(ctx, s.q(), "", t.ProjectID)
	if err != nil {
		return nil, err
	}
	// Workers delegate as the owning user (R7): the authz matrix is the
	// same for both manager and worker surfaces on this action.
	if err := requireOwner(actor, p.UserID); err != nil {
		return nil, err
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
	// no-grant has no manual counterpart); workspace pressure likewise.
	if sample := s.ActivePressure(p.TargetWorkspaceID); sample != nil && sample.Pressured() {
		return nil, &GuardError{Code: GuardBackpressure, Detail: "the target workspace is under resource pressure (" + sample.Summary() + ") — claiming pauses until it clears"}
	}
	// Suspension freeze (suspend.go): the manual lever refuses loud too
	// — the spawn would auto-RESUME a suspended workspace through the
	// activator. The task stays backlog-ready; task_start succeeds
	// after resume with no cleanup.
	if s.workspaceSuspended(ctx, p.TargetWorkspaceID) {
		return nil, &GuardError{Code: GuardBackpressure, Detail: "the target workspace is suspended — claims and dispatches resume when the workspace does (the freeze holds existing claims; no attempts burn)"}
	}
	if cs := s.concurrencyFor(ctx, p); cs.UserAtCap || cs.GlobalAtCap {
		return nil, &GuardError{Code: GuardConcurrency, Detail: "concurrency limit reached (per-user or per-instance in_progress cap) — the task stays ready; retry when a claim completes"}
	}

	tx, err := s.store.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	// Slots cap under the project row lock (the same arbitration as
	// claim_next — a manual dispatch is not a slots bypass). The count is
	// claim-based, matching eligibleProjectsSQL: an unclaimed in_progress
	// row (a bounce waiting on the sweep) holds no worker slot.
	var locked bool
	if err := tx.QueryRow(ctx, `
		SELECT p.id IS NOT NULL FROM projects p
		WHERE p.id=$1 AND p.status='active'
		  AND (p.slot_cooldown_until IS NULL OR p.slot_cooldown_until < now())
		  AND (SELECT count(*) FROM tasks t2 WHERE t2.project_id=p.id AND t2.stage='in_progress'
		     AND t2.claim_token IS NOT NULL) < p.worker_slots
		FOR UPDATE OF p SKIP LOCKED`, p.ID).Scan(&locked); err != nil {
		if err == pgx.ErrNoRows {
			return nil, &GuardError{Code: GuardProjectState, Detail: "project at capacity or cooled down — no slot for a manual dispatch"}
		}
		return nil, err
	}

	cur, err := s.store.taskForUpdate(ctx, tx, t.ID)
	if err != nil {
		return nil, err
	}
	// Re-check BOTH predicates under the row lock (r1-C5): a dependency
	// added in the resolve window must not be dispatched through.
	if cur.Stage != StageBacklog || cur.IsBlocked {
		return nil, &GuardError{Code: GuardStage, Detail: "the task left backlog or became blocked — server-arbitrated refusal"}
	}
	if cur.PendingInput {
		return nil, &GuardError{Code: GuardStage, Detail: "the row is pending_input-flagged — server-arbitrated refusal (000050)"}
	}

	// The escalation check mirrors the claim (pre-increment attempts >= N).
	if cur.Attempts >= s.cfg.AttemptsCap {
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
		evt, err := recordEventTx(ctx, tx, p.ID, engineEventID("escalate", t.ID, cur.Attempts), "escalate",
			"task", t.ID, Actor{Kind: ActorSystem, Surface: "engine"},
			map[string]any{"task_id": t.ID, "attempts": cur.Attempts, "exhausted": true})
		if err != nil {
			return nil, err
		}
		if err := s.commitPublishing(ctx, tx, evt); err != nil {
			return nil, err
		}
		// #1922: the escalated echo's task copy rides the same read-edge
		// translation (assignee is NULL on this path today; uniform guard).
		et := s.mustTask(ctx, t.ID)
		s.translateTaskReads(ctx, et)
		return &Claim{TaskID: t.ID, Escalated: true, Task: et}, nil
	}

	var c Claim
	var lease time.Time
	var attemptsDone int
	if err := tx.QueryRow(ctx, `
		UPDATE tasks t SET stage='in_progress', stage_entered_at=now(),
			claim_token=gen_random_uuid(), assignee_session=NULL, implementer_session=NULL, claim_persona=NULL,
			lease_expires_at=now()+make_interval(secs=>$2::float8),
			last_progress_at=now(), attempts=attempts+1,
			claim_incremented_attempts=true,
			-- the claim mint RESETS the lease-episode slots: a prior
			-- episode's nudge/heartbeat evidence must never inherit into
			-- the fresh claim (the review's stale-slot finding). The
			-- typed wait clears with the mint too (migration 000060:
			-- every mint clears wait_on/wait_reason — episode state).
			nudge_id=NULL, nudged_at=NULL, last_heartbeat_at=NULL, busy_renews=0, no_advance_renews=0,
			wait_on=NULL, wait_reason=NULL
		WHERE t.id=$1
		RETURNING t.id, t.short_id, t.project_id, t.epic_id, t.claim_token::text,
		          (SELECT p.target_workspace_id::text FROM projects p WHERE p.id = t.project_id),
		          t.lease_expires_at, t.attempts`,
		t.ID, s.cfg.LeaseDuration.Seconds()).
		Scan(&c.TaskID, &c.ShortID, &c.ProjectID, &c.EpicID, &c.ClaimToken, &c.WorkspaceID, &lease, &attemptsDone); err != nil {
		return nil, err
	}
	c.LeaseExpiresAt = lease
	c.Assignee = "" // stamped at spawn (R9)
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
		evtID = engineEventID("task_start", t.ID, attemptsDone)
	}
	evt, err := recordEventTx(ctx, tx, p.ID, evtID, "task_start", "task", t.ID,
		actor, map[string]any{"task_id": t.ID, "attempts": attemptsDone})
	if err != nil {
		return nil, err
	}
	if err := s.commitPublishing(ctx, tx, evt); err != nil {
		return nil, err
	}
	s.spawnAfter(ctx, &c)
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

// engineEventID builds a deterministic system event id (grant episodes are
// unique by task+attempts; replays are inert by the (project_id, id) PK).
func engineEventID(action, taskID string, attempts int) string {
	return "engine:" + action + ":" + taskID + ":" + itoa(attempts)
}

// claimOnce runs one claim round in its own transaction: lock project →
// lock candidate → grant (the ONLY attempts increment) or escalate
// (pre-increment attempts >= N withholds the grant) → DRR counters.
func (s *Service) claimOnce(ctx context.Context, workerID, workspaceID string) (*Claim, string, string, error) {
	tx, err := s.store.pool.Begin(ctx)
	if err != nil {
		return nil, "", "", err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var projectID string
	if err := tx.QueryRow(ctx, eligibleProjectsSQL, workspaceID).Scan(&projectID); err != nil {
		if err == pgx.ErrNoRows {
			return nil, "none", "", nil
		}
		return nil, "", "", err
	}

	var taskID string
	var attempts int
	var fromStage, implementer string // the re-claim arm's inputs: a bounced row's origin and its recorded implementer
	if err := tx.QueryRow(ctx, candidateSQL, projectID).Scan(&taskID, &attempts, &fromStage, &implementer); err != nil {
		if err == pgx.ErrNoRows {
			// Locked the project, no candidate: project-level emptiness.
			return nil, "project_empty", projectID, nil
		}
		return nil, "", "", err
	}

	// #1747 backpressure — the claim choke point's QUIET gates (over-cap
	// and pressure are never errors; the row stays ready and the sweep
	// retries; reads surface waiting_on / backpressure informational
	// notes). (a) workspace resource pressure: agentd's last sample says
	// the target pod is pressured — stop claiming into it until the
	// sample clears (hysteresis reporter-side, TTL here). (b) the
	// concurrency caps: per-owner and per-instance in_progress bounds —
	// the counts ride inFlightCountsForProject (service.go: the engine
	// and reconciler stay ownership-agnostic BY CONSTRUCTION, §4.7 —
	// this file never reads the owner column).
	counts, targetWS, err := s.inFlightCountsForProject(ctx, tx, projectID)
	if err != nil {
		return nil, "", "", err
	}
	if sample := s.ActivePressure(targetWS); sample != nil && sample.Pressured() {
		return nil, "pressured", projectID, nil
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

	sysActor := Actor{Kind: ActorSystem, Surface: "engine"}

	// The escalation check rides the same transaction: the (N+1)th claim
	// attempt (pre-increment attempts >= N) grants nothing — the task
	// lands pending_input/escalated instead (§4.4). No lease, no token,
	// no spawn; attempts stay at N. The gate arms the FRESH-STORY arm
	// only — the model's Reclaim carries no attempts guard, and a
	// bounce is an iteration inside the verdict chain, never an attempt
	// (#1832): a bounced row at the cap still re-claims (its verdict
	// chain continues), and the escalation lands on the story's next
	// FRESH serving (a requeue/rearm through backlog → claim).
	if fromStage == StageBacklog && attempts >= s.cfg.AttemptsCap {
		// Salvage-prefer terminal (§5.2): before the failed terminal,
		// consult the seam under the row lock — differing salvage facts
		// depose-with-salvage (S5 pointer + rearm posture + backoff
		// cooldown) instead of failing. Inert source / no signals /
		// identical facts (the loop bound) ⇒ today's terminal below,
		// byte-identical.
		cur, err := s.store.taskForUpdate(ctx, tx, taskID)
		if err != nil {
			return nil, "", "", err
		}
		deposed, deposeEvt, deposedSession, err := s.salvageDeposeAtCap(ctx, tx, projectID, cur, attempts)
		if err != nil {
			return nil, "", "", err
		}
		if deposed {
			if err := s.commitPublishing(ctx, tx, deposeEvt); err != nil {
				return nil, "", "", err
			}
			// The DEPOSED directive rides the existing depose sender
			// seam (best-effort, post-commit; the exhaustion row is
			// typically identity-less — the reclaims cleared it — so
			// this fires only when a last implementer survives).
			s.deliverDeposedDirective(ctx, projectID, taskID, cur.ShortID, deposedSession)
			// The re-pooled row is claimable behind its cooldown: feed
			// the dispatch drive.
			s.pokeDrive(projectID)
			return &Claim{TaskID: taskID, Escalated: true, Task: s.mustTask(ctx, taskID)}, "escalated", projectID, nil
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
			return nil, "", "", err
		}
		if tag.RowsAffected() == 0 {
			return nil, "project_empty", projectID, nil // raced away: retry
		}
		if err := writeTransition(ctx, txQ{tx}, taskID, StageBacklog, StageFailed, "", sysActor); err != nil {
			return nil, "", "", err
		}
		evt, err := recordEventTx(ctx, tx, projectID, engineEventID("escalate", taskID, attempts), "escalate",
			"task", taskID, sysActor,
			map[string]any{"task_id": taskID, "attempts": attempts, "exhausted": true})
		if err != nil {
			return nil, "", "", err
		}
		if err := s.commitPublishing(ctx, tx, evt); err != nil {
			return nil, "", "", err
		}
		return &Claim{TaskID: taskID, Escalated: true, Task: s.mustTask(ctx, taskID)}, "escalated", projectID, nil
	}

	// The grant: one statement, one arbiter (D8-class). attempts has
	// exactly ONE increment site on the claim path: this statement — and
	// the increment fires only on the fresh-story (backlog) arm. The
	// unified re-claim arm (a bounced in_progress row — the model's
	// Reclaim) keeps attempts untouched (a bounce is an iteration inside
	// the verdict chain, never an attempt — #1832); the
	// claim_incremented_attempts flag rides the same CASE so the
	// throttle rollback never decrements an attempt nobody incremented.
	// The assignee is NULL at claim time on the fresh-story arm — the
	// fresh session's identity is minted at SPAWN (ruling R9 + design
	// §4.4: "assignee_session is that fresh session's identity, minted
	// at spawn"); the spawn stamps it and re-arms the lease from stamp
	// time, so spawn latency never burns the worker's lease window
	// (r1-C4). The re-claim arm stamps the recorded implementer IN the
	// mint (#1959's never-token-less shape — no async stamp is awaited;
	// a dead original's fresh-worker fallback overwrites the stamp with
	// its own).
	var c Claim
	var lease time.Time
	var attemptsDone int
	// The typed mint shape (the pre-unification bounce mint's own):
	// nil = the fresh-story arm's identity-minted-at-spawn shape (R9);
	// non-nil = the re-claim arm's #1959 never-token-less stamp.
	var assignee *string
	if fromStage == StageInProgress && implementer != "" {
		impl := implementer
		assignee = &impl
	}
	if err := tx.QueryRow(ctx, `
		UPDATE tasks t SET stage='in_progress', stage_entered_at=now(),
			claim_token=gen_random_uuid(), assignee_session=$3, implementer_session=NULL, claim_persona=NULL,
			lease_expires_at=now()+make_interval(secs=>$2::float8),
			last_progress_at=now(),
			attempts=attempts+(CASE WHEN t.stage='backlog' THEN 1 ELSE 0 END),
			claim_incremented_attempts=(t.stage='backlog'),
			-- the claim mint RESETS the lease-episode slots: a prior
			-- episode's nudge/heartbeat evidence must never inherit into
			-- the fresh claim (the review's stale-slot finding). The
			-- typed wait clears with the mint too (migration 000060).
			nudge_id=NULL, nudged_at=NULL, last_heartbeat_at=NULL, busy_renews=0, no_advance_renews=0,
			wait_on=NULL, wait_reason=NULL
		WHERE t.id=$1
		RETURNING t.id, t.short_id, t.project_id, t.epic_id, t.claim_token::text,
		          (SELECT p.target_workspace_id::text FROM projects p WHERE p.id = t.project_id),
		          t.lease_expires_at, t.attempts`,
		taskID, s.cfg.LeaseDuration.Seconds(), assignee).
		Scan(&c.TaskID, &c.ShortID, &c.ProjectID, &c.EpicID, &c.ClaimToken, &c.WorkspaceID, &lease, &attemptsDone); err != nil {
		return nil, "", "", err
	}
	c.LeaseExpiresAt = lease
	c.Assignee = "" // stamped at spawn
	if assignee != nil {
		c.Assignee = implementer // the re-claim's mint-stamped identity mirrors the row's live stamp
	}

	// DRR: unit cost per claim keeps vft globally comparable (it is simply
	// claims served); the deficit consumes the round allowance.
	if _, err := tx.Exec(ctx, `
		UPDATE epics SET vft = vft + 1, deficit = deficit + 1
		WHERE id = (SELECT epic_id FROM tasks WHERE id=$1)`, taskID); err != nil {
		return nil, "", "", err
	}
	// The stage transition row rides the fresh-story arm only: the
	// unified re-claim arm's row is already in_progress (the bounce exit
	// wrote the in_review→in_progress move; a self-transition row would
	// be a lie the stage machine never enumerated).
	if fromStage == StageBacklog {
		if err := writeTransition(ctx, txQ{tx}, taskID, StageBacklog, StageInProgress, "", sysActor); err != nil {
			return nil, "", "", err
		}
	}
	// The audit row: 'claim' for the fresh-story arm; 'reclaim' for the
	// unified predicate's in_progress arm (the model's Reclaim action —
	// the action vocabulary the rc1 reclaim already uses). The reclaim
	// id cannot key on attempts (the re-claim leaves attempts untouched —
	// repeated bounces would collide and the ON CONFLICT no-op would
	// drop the audit row), so it keys on the mint episode's nanotime —
	// the personaClaimEventTx discipline for attempts-stable claims.
	evtAction, evtID := "claim", engineEventID("claim", taskID, attemptsDone)
	if fromStage == StageInProgress {
		evtAction = "reclaim"
		evtID = "engine:reclaim:" + taskID + ":" + strconv.FormatInt(time.Now().UnixNano(), 10)
	}
	evt, err := recordEventTx(ctx, tx, c.ProjectID, evtID, evtAction,
		"task", taskID, sysActor, map[string]any{"task_id": taskID, "worker": workerID, "attempts": attemptsDone})
	if err != nil {
		return nil, "", "", err
	}
	if err := s.commitPublishing(ctx, tx, evt); err != nil {
		return nil, "", "", err
	}

	// R9 fresh-per-task: claim-then-spawn, AFTER commit. A spawn failure
	// never revokes the claim — the lease-lapse path heals. The unified
	// re-claim arm with a recorded implementer is the #1959 bounce
	// delivery instead of a fresh spawn: the claim rides the ORIGINAL
	// implementer's live session (the mint stamped the identity; the
	// never-token-less shape holds), and a gone/unresponsive original
	// falls back to the fresh-worker spawn inside redispatchBounce's
	// consults (turn evidence, the delivery seam).
	if fromStage == StageInProgress && implementer != "" {
		s.redispatchBounce(ctx, taskID, c.ClaimToken, implementer)
	} else {
		s.spawnAfter(ctx, &c)
	}
	c.Task = s.mustTask(ctx, taskID)
	return &c, "granted", c.ProjectID, nil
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
// rollover precondition). The candidate predicate mirrors candidateSQL's
// unified form: an unclaimed eligible story, backlog OR in_progress — a
// bounced row waiting on the sweep must roll the DRR round exactly like a
// backlog one (a quantum-1 fleet would otherwise park the bounce behind a
// quota no candidate can retire).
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
			  AND t.stage IN ('backlog','in_progress') AND t.claim_token IS NULL
			  AND NOT t.is_blocked AND NOT t.paused AND NOT t.pending_input
			  AND (t.cooldown_until IS NULL OR t.cooldown_until < now()))`, workspaceID).Scan(&exists)
	return exists, err
}

// spawnAfter invokes the fresh-worker seam and records the spawned session
// as the assignee (guarded: a concurrently reclaimed row drops the spawn).
func (s *Service) spawnAfter(ctx context.Context, claim *Claim) {
	if s.spawner == nil {
		return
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
	// pointer-less charter, never a failed spawn.
	if claim.Salvage == nil {
		if claim.Task != nil && claim.Task.Salvage != nil {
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
	p, err := s.store.resolveProject(ctx, s.q(), "", projectID)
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
