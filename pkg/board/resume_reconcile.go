// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package board

import (
	"context"
	"log/slog"
	"time"
)

// resume_reconcile.go — the lease→session→claim-token chain reconcile
// (the 2026-12-15 dispatch-starvation incident, tsk-open-moonlight-strolls;
// the #2356 phantom-reap generalized off the session-existence vouch).
//
// THE INCIDENT (the charter's evidence, mechanism CONFIRMED by the
// instrumented reproduction pinned in resume_reconcile_integration_test.go):
//
//	A compute refresh killed every worker session in the workspace but
//	killed NONE of their claims' leases (24h TTL, minted ~07:2x). Three
//	arms each declined to converge the ghost claims, and together they
//	starved the dispatcher for ~8 hours:
//
//	  1. THE LADDER IS LAPSE-KEYED: rc1Reclaims' victim scan reads
//	     `lease_expires_at < now()` — a LIVE lease is invisible to every
//	     quiet/nudge/wedge arm. The ghost claims never entered the victim
//	     set, so no sentinel was ever armed against them.
//	  2. THE PHANTOM REAP'S VOUCH IS SESSION-EXISTENCE: the session index
//	     is control-plane state — its rows PERSIST across a pod recreation
//	     (and the harness store's boot reseed re-attests every historical
//	     session), so a refresh-killed session still "resolves". The reap
//	     declined; the ghost kept its slot.
//	  3. THE SLOT GATE COUNTED THE GHOSTS: slotOccupancyWhere counts
//	     `lease_expires_at >= now()` — the ghosts occupied the project's
//	     worker_slots for the whole lease lifetime. The dispatch drive
//	     no-minted (the quiet gate) every 30s sweep.
//
//	And the amplifier: the induced idleness fired the idle-suspend
//	heuristic. While suspended the drive SKIPS the workspace, the freeze
//	RENEWS the ghost leases forever, and the phantom reap SKIPS frozen
//	workspaces — so a workspace with a FREE slot (the 15:1x observation:
//	1/2 in use) still minted nothing for hours. The suspension did not
//	cause the starvation; it entombed it.
//
// THE FIX — match the CHAIN, not session-existence. A live claim is a
// STALE LEASE HOLDER when its owning session shows NO live-process
// evidence binding it to the claim:
//
//	lease  : the row's live claim (stage, token, live lease, non-pending)
//	session: the assignee identity (index row OR phrase form)
//	token  : the session's claim-directed evidence that it is WORKING
//	         THIS claim or is a LIVE process able to continue it:
//	           - a FRESH presence row in a WORKING state
//	             (mid_turn/suspended_ask — a turn attestation IS a live
//	             process; the #2100 ruling), OR
//	           - THE SAME-GENERATION LEG: a non-dead presence row for
//	             the session published under the harness generation
//	             (one run of the supervised opencode/pi child) that is
//	             STILL the workspace's live channel generation (fresh
//	             channel beat), where that generation started at or
//	             before the claim mint (the child that hosted the claim
//	             has not been restarted since — migration 000076), OR
//	           - membership in the workspace's LIVE session set
//	             (SessionLiveSource — the pod's own process registry:
//	             the wsstate ACTIVE set, admission + TTL + the
//	             boot-epoch converge pass, so a refresh-killed session's
//	             stale entry is cleared by evidence, not by hope).
//
// Session-index EXISTENCE is deliberately NOT evidence: that is the
// exact vouch the incident defeated (the charter's "not session-
// existence alone"). A fresh idle/unknown presence row ON ITS OWN is
// likewise NOT evidence: the boot reseed publishes unknown/idle rows for
// every historical session from the SAME live agentd, so a non-working
// row alone attests the POD, never the SESSION. The same-generation leg
// is what makes a non-working row evidence: it is honored only when the
// harness child has NOT restarted since the claim, so a reseed's rows
// (stamped with a generation that postdates the mint) never qualify. An ARMED sentinel (nudge_id
// set) is skipped — the ladder owns that episode (no second writer on a
// row the quiet arms are actively converging). A frozen workspace is
// skipped — the freeze owns it (the phantom reap's own posture).
//
// THE LIVENESS SOURCE FOR AGENTD-SPAWNED BOARD WORKERS
// (tsk-olive-drifter-verifies, found root-causing the 0.44.81 reaps):
// wsstate ACTIVE admission happens only on the USER proxy path
// (api/internal/handlers/proxy_connections.go checkAndAddActiveSession),
// so a board worker agentd spawned is never in LiveSessions once its
// turn is idle — in either agentd mode (main and sidecar). The wsstate
// ACTIVE set is the BUSY/concurrency set: it gates maxSessions turn
// admission (opencode's SQLite must never run two turns of one session),
// and the reconcile's present-but-idle clear evicts every session the
// pod reports idle. Admitting workers on their board API calls
// (heartbeat/wait/move) was rejected: it would charge idle workers
// against the user's turn slots, the idle clear would evict them within
// one reconcile tick anyway, and a worker that stops calling (the very
// case at issue) would still go dark. The chosen source is the
// same-generation leg above, which needs no admission at all:
//
//	evidence(claim) = the session's presence row (state <> dead) carries
//	  the harness generation of the workspace's CURRENT channel beat
//	  (fresh within PresenceChannelStaleAfter), and that generation's
//	  start (rendered in the store's clock: write time minus the
//	  reported generation age) is at or before the claim mint
//	  (last_progress_at — set only by mints).
//
// WHY THE HARNESS GENERATION, NOT THE AGENTD PROCESS (review r1): the
// worker's turn runs in the supervised child, and the boundary that
// kills it is the child's. An opencode respawn or a workspace-container
// restart inside one agentd process fires Reseed(GenerationChange),
// which re-publishes fresh non-dead rows for every historical session —
// keyed on the agentd process, those rows would vouch the killed
// workers' claims forever. Conversely a sidecar-only agentd restart
// leaves the child (and its workers) running; keyed on the agentd
// process it would false-reap them. The generation is therefore minted
// where the child is observed: single-container mode mints a fresh id
// on every child start (managedProcess.onChildStarted); sidecar mode
// derives it from the supervisor's status (supervisor boot id, child
// PID, restart epoch, child start time), so a restarted sidecar
// re-derives the SAME generation and start instant for the same child.
// Until a generation is observed the publisher sends none (no evidence).
//
// So an idle-but-alive worker with no declared wait (a turn that forgot
// board_wait, a long pause) holds its claim for as long as the child
// that hosted the claim keeps running — the quiet-wake ladder owns
// waking it — while a refresh-killed worker still converges: the new
// generation starts after the mint, so every row it re-publishes (the
// reseed) is not evidence, and the mint-age grace reaps it as before. A
// publisher without the fields writes NULLs, which are no evidence (the
// pre-fix behavior). A session DELETED in the same generation keeps its
// last row; the phantom reap (which runs first and keys on the
// session's death mark) owns that claim. THE HOLD'S BOUND: unlike the
// event-wait hold there is no max-wait clock — the hold lasts exactly as
// long as the evidence (the child keeps running and the channel keeps
// beating); the lease TTL and the quiet-wake ladder own the episode
// meanwhile (spec/tla/README.md's scope note).
//
// WHAT THIS ARM IS NOT: it is not the wake machinery. A session that is
// LIVE (in the set, or vouched by the same-generation leg) but idle between
// turns is the quiet-wake's constituency — its claim is NEVER reaped
// here; the chain holds (the session can continue the claim). The
// remaining fault window is a live-but-idle session with NO
// same-generation evidence (the presence publisher off, an agentd image
// that predates the generation fields, a dark channel) past the ACTIVE set's recovery
// window with no working presence and no armed sentinel: it has no live
// evidence and converges here — depose-or-lapse with the
// work preserved on the workspace (the deliverable rides the tree; the
// row re-feeds through the ordinary machinery). That is the honest
// no-live-evidence posture, the same one the live-vs-restored read-edge
// derivation documents.
//
// ORDERING (deliverable 2): the arm runs in the sweep BEFORE the
// pending coupling and the dispatch drive — reap, then feed. On
// workspace resume (the frozen→running transition this arm observes)
// the SAME sweep performs the reap and then re-opens the dispatch: the
// starved window must never re-open. The resume edge is logged
// explicitly (deliverable 3): reaped leases with session, story, and
// mint age, then the post-reconcile slot state per affected workspace.
//
// SAFETY VALVE: ResumeReconcileGrace <= 0 disables the arm entirely —
// the born-red control (the disabled posture is the pre-fix world, the
// starved window, pinned). The default grace is the phantom reap's own
// 5m: the same "how long may a live claim's owner show no evidence"
// bound, riding the claim-mint clock (last_progress_at — the exact
// grace proxy phantom_reap.go already standardized; the persona
// re-arm's in-place mint makes stage_entered_at unusable, review r1).

// SessionLiveSource answers "which sessions in this workspace have a
// LIVE process right now?" — the pod's own operational registry (the
// production adapter reads the wsstate ACTIVE set: admission on live
// contact, the auto-recovery TTL, the boot-epoch converge pass that
// clears a proven-restarted pod's stale entries). One batched question
// per workspace per sweep (the call-hygiene rule: in-memory or one
// store read, never a Kubernetes round trip). Absent from the answer =
// no live-process evidence (the honest reading — absence of evidence
// never decodes as life, liveness.go's discipline).
//
// NIL = INERT: the arm requires the live-process leg. Without it the
// chain check would false-reap live workers in deployments with the
// presence publisher off (no working-state rows to vouch them) — the
// AssigneeLivenessSource house pattern: every guarantee holds at nil,
// and nil means the reconcile reduces to the phantom reap's existing
// behavior byte-identically.
//
// AN ERROR IS DARK: a source that cannot answer returns an error and
// the arm SKIPS its reaps for that workspace this sweep (the suspend
// source's mirror rule — "a broken source must not freeze the fleet's
// leases forever" becomes "a broken source must not depose the fleet's
// claims on a dark leg"). An outage must never read fleet-wide
// "no session is alive".
type SessionLiveSource interface {
	LiveSessions(ctx context.Context, workspaceID string) (map[string]bool, error)
}

// WithSessionLiveSource installs the chain check's live-process leg
// (the app's wsstate-backed adapter). Nil (or absent) = the arm is
// inert (pinned).
func WithSessionLiveSource(src SessionLiveSource) Option {
	return func(s *Service) { s.sessionLive = src }
}

// resumeVictim is one scanned stale-lease candidate (the sibling arms'
// unlocked-scan + guarded-write shape).
type resumeVictim struct {
	id, project, episode, stage string
	failures                    int32
	shortID, assignee           string
	ws                          string
	token                       string
	mintAgeSecs                 float64
}

// mintAge renders the scan's mint-age seconds (the claim-mint clock —
// last_progress_at, the phantom arm's grace proxy) as a duration.
func (v resumeVictim) mintAge() time.Duration {
	return time.Duration(v.mintAgeSecs * float64(time.Second))
}

// resumedWorkspace is one observed frozen→running transition (the
// resume edge's log record).
type resumedWorkspace struct {
	id        string
	frozenFor time.Duration
	// reaps is THIS workspace's own reap count from the same pass
	// (the resume log's per-workspace honesty — review r1: stamping
	// the sweep-wide counter on every resumed line misattributed the
	// fleet's reaps to workspaces that reaped none).
	reaps int
}

// rcResumeReconcile reaps live claims whose lease→session→claim-token
// chain is broken (the owning session shows no live-process evidence).
// Runs in the sweep's RC1 lease family, AFTER the phantom reap and
// BEFORE the pending coupling + dispatch drive — the reap-then-feed
// ordering (deliverable 2). Returns the number of reaps that landed
// and the resumed workspaces observed this pass (the resume edge).
func (s *Service) rcResumeReconcile(ctx context.Context) (int, []resumedWorkspace, error) {
	grace := s.cfg.resumeReconcileGraceOrDefault()
	if grace <= 0 || s.sessionLive == nil {
		// The disabled posture (the born-red control) or the unwired
		// live leg: the reconcile is inert — the phantom reap's own
		// behavior stands byte-identically.
		return 0, nil, nil
	}
	frozen := s.suspendSnapshot(ctx)
	resumed := s.observeFrozenTransitions(frozen)

	fresh := s.cfg.presenceFreshnessOrDefault().Seconds()
	rows, err := s.q().Query(ctx, `
		SELECT t.id, t.project_id, COALESCE(t.lease_expires_at::text, 'null'), t.failure_count,
			COALESCE(t.short_id,''), COALESCE(t.assignee_session,''),
			COALESCE(p.target_workspace_id::text,''), t.stage, t.claim_token,
			EXTRACT(EPOCH FROM (now() - COALESCE(t.last_progress_at, t.stage_entered_at))),
			EXISTS (
				SELECT 1 FROM session_presence sp
				WHERE sp.workspace_id = p.target_workspace_id
				  AND (sp.session_id = t.assignee_session
				       OR sp.session_id IN (SELECT si2.session_id FROM session_index si2
				                            WHERE si2.workspace_id = p.target_workspace_id::text
				                              AND lower(si2.short_id) = lower(t.assignee_session)))
				  AND sp.state IN ('mid_turn','suspended_ask')
				  AND sp.published_at > now() - make_interval(secs=>$2::float8)
			),
			-- THE SAME-GENERATION LEG (tsk-olive-drifter-verifies): the
			-- session's row was published under the harness generation (one
			-- run of the supervised opencode/pi child) that is STILL the
			-- workspace's live channel generation (fresh beat), and that
			-- generation started at or before the claim mint — the child
			-- that hosted the claim is still the running child. Any state
			-- but dead (an idle row publishes once and then ages; the
			-- channel beat is the ongoing attestation).
			EXISTS (
				SELECT 1 FROM session_presence sp
				JOIN presence_channels pc ON pc.workspace_id = sp.workspace_id
				WHERE sp.workspace_id = p.target_workspace_id
				  AND (sp.session_id = t.assignee_session
				       OR sp.session_id IN (SELECT si3.session_id FROM session_index si3
				                            WHERE si3.workspace_id = p.target_workspace_id::text
				                              AND lower(si3.short_id) = lower(t.assignee_session)))
				  AND sp.state <> 'dead'
				  AND sp.harness_generation IS NOT NULL
				  AND sp.harness_generation = pc.harness_generation
				  AND pc.harness_generation_started_at IS NOT NULL
				  AND pc.harness_generation_started_at <= COALESCE(t.last_progress_at, t.stage_entered_at)
				  AND pc.last_beat_at > now() - make_interval(secs=>$3::float8)
			)
		FROM tasks t
		JOIN projects p ON p.id = t.project_id
		WHERE t.stage IN ('in_progress','in_review')
		  AND t.claim_token IS NOT NULL
		  AND COALESCE(t.assignee_session,'') <> ''
		  AND NOT t.pending_input
		  AND t.lease_expires_at >= now()
		  -- THE MINT-AGE GRACE (the claim-mint clock, phantom_reap.go's
		  -- standard): a just-minted claim is never reaped for its own
		  -- spawn→stamp→register window.
		  AND COALESCE(t.last_progress_at, t.stage_entered_at) < now() - make_interval(secs=>$1::float8)
		  -- NO ARMED SENTINEL: a nudged episode is the ladder's — the
		  -- quiet arms own its verdict (no second writer).
		  AND t.nudge_id IS NULL
		  -- A FRESH HEARTBEAT IS LIVE-PROCESS EVIDENCE (tsk-solvent-sunrise-
		  -- verifies, the 2026-12-30 restart incident): a nudge answered
		  -- with board_heartbeat clears the sentinel and extends the lease —
		  -- the worker just proved it is alive and holds the token. Inside
		  -- this arm's own window (the grace) the claim is never read as
		  -- "no live-process evidence"; the guarded write re-checks it
		  -- under the row lock for a heartbeat landing after this scan.
		  AND (t.last_heartbeat_at IS NULL OR t.last_heartbeat_at < now() - make_interval(secs=>$1::float8))
		  -- AN ACTIVE EVENT-WAIT HOLDS THE CLAIM (2026-12-29 P0): a worker
		  -- that declared board_wait{waitOn:event} (ci_green / pr_merged)
		  -- ends its turn and goes idle BY DESIGN (wait.go, event_wait_hold.go);
		  -- its claim must not be read as "no live-process evidence". The
		  -- sibling arms guard the same way (reconciler.go's
		  -- wait_on IS DISTINCT FROM 'event'). The EventWaitMax bound
		  -- (event_wait_hold.go) is what ends an over-long wait.
		  --
		  -- THE DEAD-HOLDER POSTURE (review r1): an event-waiter has no
		  -- running process BY DESIGN, live or after a pod refresh, so
		  -- process evidence cannot tell them apart; the board's event wake
		  -- resumes the claim by prompting the SESSION. The discriminator is
		  -- therefore the session itself: an event-waiting claim is held
		  -- while its session still exists (not tombstoned) in the session index,
		  -- and reaped (as before) once the session is gone. When the index row
		  -- outlives the harness session, the wake's provably-dead verdict
		  -- clears wait_on (dead_subscriber.go), and the row then takes this
		  -- arm's ordinary path on the next sweep.
		  AND (t.wait_on IS DISTINCT FROM 'event'
		       OR NOT EXISTS (SELECT 1 FROM session_index si
		                      WHERE si.workspace_id = p.target_workspace_id::text
		                        AND si.deleted_at IS NULL
		                        AND (si.session_id = t.assignee_session
		                             OR lower(si.short_id) = lower(t.assignee_session))))
		  AND p.target_workspace_id IS NOT NULL`,
		grace.Seconds(), fresh, s.cfg.presenceChannelStaleAfterOrDefault().Seconds())
	if err != nil {
		return 0, resumed, err
	}
	var candidates []resumeVictim
	// task id → the assignee showed claim-directed presence evidence: a
	// fresh working-state row OR the same-generation leg.
	presenceVouched := map[string]bool{}
	for rows.Next() {
		var v resumeVictim
		var working, sameGen bool
		if err := rows.Scan(&v.id, &v.project, &v.episode, &v.failures, &v.shortID, &v.assignee,
			&v.ws, &v.stage, &v.token, &v.mintAgeSecs, &working, &sameGen); err != nil {
			rows.Close()
			return 0, resumed, err
		}
		candidates = append(candidates, v)
		presenceVouched[v.id] = working || sameGen
	}
	rows.Close()

	// THE CHAIN CHECK: resolve each candidate's identity forms (the raw
	// harness id + the #1756 phrase) and ask the live-process leg once
	// per workspace (the call-hygiene rule). The identity resolution is
	// DB-side (the index maps phrase → raw id); the live consult is the
	// seam's. A session is LIVE when EITHER form is in the set; the
	// presence working-state row vouches independently.
	liveByWS := map[string]map[string]bool{}
	wsDark := map[string]bool{}      // workspaces whose live leg is DARK this sweep (no reaps ride it)
	phraseRaw := map[string]string{} // phrase ref → raw session id (per scan)
	var victims []resumeVictim
	for _, v := range candidates {
		if frozen[v.ws] {
			continue // the freeze owns the episode (the phantom posture)
		}
		if presenceVouched[v.id] {
			continue // claim-directed evidence: a working-state attestation or the same-generation leg
		}
		live, ok := liveByWS[v.ws]
		if !ok {
			l, err := s.sessionLive.LiveSessions(ctx, v.ws)
			if err != nil {
				// DARK: cannot ask is not "no session is alive" — the
				// suspend-source honesty rule's mirror. No reap rides a
				// dark leg; the next sweep retries (the loud gauge is the
				// adapter's).
				slog.WarnContext(ctx, "board: resume reconcile live leg DARK — no reaps this sweep",
					"workspace_id", v.ws, "err", err.Error())
				wsDark[v.ws] = true
				liveByWS[v.ws] = map[string]bool{}
				continue
			}
			if l == nil {
				l = map[string]bool{}
			}
			liveByWS[v.ws] = l
			live = l
		}
		if wsDark[v.ws] {
			continue
		}
		raw := s.resolveAssigneeRaw(ctx, v.ws, v.assignee)
		if raw != v.assignee {
			phraseRaw[v.assignee] = raw
		}
		if live[v.assignee] || (raw != v.assignee && live[raw]) {
			continue // live-process evidence: the session can continue the claim
		}
		victims = append(victims, v)
	}
	if len(victims) == 0 {
		return 0, resumed, nil
	}

	sys := Actor{Kind: ActorSystem, Surface: SurfaceReconciler}
	applied := 0
	// THE SLOT-STATE LOG'S SCOPE (review r1): count reaps where they
	// LAND — per workspace, in the write loop — so a multi-workspace
	// sweep's slot-state line carries that workspace's OWN reap count
	// (stamping the sweep-wide counter on every workspace was a
	// misattribution), and only a workspace whose reap LANDED logs the
	// slot state (a scan hit whose guarded write raced a concurrent
	// writer is converged by them, not touched by this pass).
	wsReaped := map[string]int{}
	for _, v := range victims {
		tx, err := s.store.pool.Begin(ctx)
		if err != nil {
			return applied, resumed, err
		}
		// The guarded write re-checks the CLAIM-IDENTITY subset of the
		// scan's predicates (the sibling arms' discipline): a concurrent
		// stage move, re-claim, or identity change between scan and
		// write yields 0 rows — converged by them. The scan-only
		// predicates (the grace, the live-evidence consults) are the
		// sweep's own milliseconds window — EXCEPT the heartbeat: the
		// write also re-checks, under the row lock it takes, that the
		// claim is the SAME evidence snapshot the scan and the live
		// consult acted on (the token, the lease the scan read) and that
		// no heartbeat landed inside the window since. A nudge response
		// between the scan and this write (tsk-solvent-sunrise-verifies:
		// heartbeat 200 extended:true, then reaped 7s later) extends the
		// lease and stamps last_heartbeat_at — either refuses the reap.
		// tsk-salted-hurdle-covers: a reviewer claim that ALREADY
		// ANSWERED (a recorded-but-refused verdict under this claim) ends
		// WITHOUT a strike — the reviewer idled because its job was done.
		// Decided under the row lock the write below reuses.
		answered, err := verdictAnsweredTx(ctx, tx, v.id)
		if err != nil {
			_ = tx.Rollback(ctx)
			return applied, resumed, err
		}
		// tsk-thematic-cathedral-squeals: a claim that reaches this write
		// with wait_on='event' has lost its session (the hold above keeps
		// every event-waiter whose session still exists). If the wait was
		// still ACTIVE the holder idled by design: released, no strike.
		waiting, waitReason, err := eventWaitActiveTx(ctx, tx, v.id, s.cfg.eventWaitMaxOrDefault())
		if err != nil {
			_ = tx.Rollback(ctx)
			return applied, resumed, err
		}
		// tsk-fuzzy-rodeo-pricks: a paused row never gains a strike
		// (paused_lapse.go) — the release lands, the count stays.
		paused, err := pausedEffectiveByIDTx(ctx, tx, v.id)
		if err != nil {
			_ = tx.Rollback(ctx)
			return applied, resumed, err
		}
		noStrike := answered || waiting || paused
		tag, err := tx.Exec(ctx, `
			UPDATE tasks SET
				`+pausedKeepImplementerSQL("$8")+`,
				claim_token=NULL, lease_expires_at=NULL, assignee_session=NULL, claim_persona=NULL,
				nudge_id=NULL, nudged_at=NULL, last_heartbeat_at=NULL, busy_renews=0, no_advance_renews=0,
				wait_on=NULL, wait_reason=NULL,
				`+answeredLastAttemptFailedSQL("$4")+`, `+answeredFailureCountSQL("$4")+`, `+answeredLastFailureAtSQL("$4")+`,
				cooldown_until=(CASE WHEN $8::bool THEN cooldown_until ELSE now()+make_interval(secs=>$3::float8) END)
			WHERE id=$1 AND stage IN ('in_progress','in_review')
			  AND NOT pending_input
			  AND claim_token=$5 AND assignee_session=$2
			  AND lease_expires_at >= now()
			  AND COALESCE(lease_expires_at::text, 'null') = $6
			  AND nudge_id IS NULL
			  AND (last_heartbeat_at IS NULL OR last_heartbeat_at < now() - make_interval(secs=>$7::float8))
			  AND (wait_on IS DISTINCT FROM 'event'
			       OR NOT EXISTS (SELECT 1 FROM session_index si
			                      JOIN projects p ON p.id = tasks.project_id
			                      WHERE si.workspace_id = p.target_workspace_id::text
			                        AND si.deleted_at IS NULL
			                        AND (si.session_id = tasks.assignee_session
			                             OR lower(si.short_id) = lower(tasks.assignee_session))))`,
			v.id, v.assignee, s.cfg.failureBackoff(int(v.failures)+1).Seconds(), noStrike,
			v.token, v.episode, grace.Seconds(), paused)
		if err != nil {
			_ = tx.Rollback(ctx)
			return applied, resumed, err
		}
		if tag.RowsAffected() == 0 {
			_ = tx.Rollback(ctx)
			continue // raced a concurrent writer: converged by them
		}
		failuresAfter := v.failures + 1
		reason := reclaimReasonFor(answered, ReclaimReasonStaleLease)
		if waiting && !answered {
			reason = ReclaimReasonSessionLostWhileWaiting
		}
		if noStrike {
			failuresAfter = v.failures
		}
		payload := map[string]any{"task_id": v.id, "stage": v.stage,
			"reason":              reason,
			"assignee":            v.assignee,
			"mint_age_seconds":    int64(v.mintAge().Seconds()),
			"failure_count":       failuresAfter,
			"verdict_answered":    answered,
			"paused":              paused,
			"last_attempt_failed": !noStrike, "last_failure_at": time.Now().UTC()}
		// the reaped worker's typed answer keys on it (claim_reaped.go)
		payload[claimTokenFingerprintKey] = claimTokenFingerprint(v.token)
		if waiting {
			payload["waiting_on"] = waitReason
			payload["detail"] = sessionLostWhileWaitingReason(waitReason)
		}
		evt, err := recordEventTx(ctx, tx, v.project, "reconciler:resume:"+v.id+":"+v.episode,
			"reclaim", "task", v.id, sys, payload)
		if err != nil {
			_ = tx.Rollback(ctx)
			return applied, resumed, err
		}
		if err := s.commitPublishing(ctx, tx, evt); err != nil {
			return applied, resumed, err
		}
		s.emitLease(ctx, LeaseEvent{
			Kind: LeaseEventReclaimed, TaskID: v.id, TaskShortID: v.shortID, ProjectID: v.project,
			Assignee: v.assignee, Reason: reason, FailureCount: failuresAfter,
		})
		staleLeaseReaps.Inc()
		countNoStrikeRelease(answered, paused)
		if waiting && !answered {
			slog.WarnContext(ctx, "board: stale lease released without a strike — "+sessionLostWhileWaitingReason(waitReason),
				"task_id", v.id, "short_id", v.shortID, "project_id", v.project,
				"workspace_id", v.ws, "assignee", v.assignee, "failure_count", failuresAfter)
			applied++
			wsReaped[v.ws]++
			continue
		}
		slog.WarnContext(ctx, "board: stale lease reaped — the lease→session→claim-token chain is broken (the owning session shows no live-process evidence; the dispatch re-feeds)",
			"task_id", v.id, "short_id", v.shortID, "project_id", v.project,
			"workspace_id", v.ws, "assignee", v.assignee,
			"mint_age_seconds", int64(v.mintAge().Seconds()), "failure_count", failuresAfter,
			"verdict_answered", answered)
		applied++
		wsReaped[v.ws]++
	}

	// THE RESUME EDGE'S OBSERVABILITY (deliverable 3): for each
	// workspace the pass reaped IN, log the post-reconcile slot state
	// — the panel's own arithmetic (slotOccupancyWhere) per project,
	// so the log answers "what does the gate read now" without a UI
	// trip. Scope is reaped-only by construction: the unsuspend leg's
	// resumed workspaces are absent here (their gate arithmetic is
	// unchanged by this pass — the reaped workspaces are the ones the
	// gate re-opens for), and each line's `reaped` count is that
	// workspace's own.
	for ws, n := range wsReaped {
		s.logResumeSlotState(ctx, ws, n)
	}
	// The resume log's reaps are per-workspace too (the same honesty
	// rule): a resumed workspace that reaped nothing logs 0, never the
	// sweep's fleet-wide count.
	for i := range resumed {
		resumed[i].reaps = wsReaped[resumed[i].id]
	}
	return applied, resumed, nil
}

// resolveAssigneeRaw resolves a #1756 phrase assignee ref to its raw
// session id (the identity forms' belt; the live set is keyed on raw
// ids). The ref itself resolves unchanged when no phrase row exists.
func (s *Service) resolveAssigneeRaw(ctx context.Context, ws, ref string) string {
	var raw string
	err := s.q().QueryRow(ctx, `
		SELECT si.session_id FROM session_index si
		WHERE si.workspace_id = $1::text AND si.deleted_at IS NULL
		  AND lower(si.short_id) = lower($2::text)
		LIMIT 1`, ws, ref).Scan(&raw)
	if err != nil {
		return ref
	}
	return raw
}

// logResumeSlotState logs the post-reconcile slot state for one
// workspace (the gate's own arithmetic per project — the health
// panel's numbers, verbatim, so the resume log carries the proof the
// gate re-opened).
func (s *Service) logResumeSlotState(ctx context.Context, ws string, reaped int) {
	rows, err := s.q().Query(ctx, `
		SELECT p.id, COALESCE(p.short_id,''), p.worker_slots,
		       (SELECT count(*) FROM tasks ts
		        WHERE ts.project_id = p.id AND `+slotOccupancyWhere+`)
		FROM projects p
		WHERE p.target_workspace_id = $1::uuid AND p.status='active'`, ws)
	if err != nil {
		return // the log is best-effort; the reap already landed
	}
	defer rows.Close()
	type slotRow struct {
		project, shortID string
		inUse, slots     int
	}
	var slots []slotRow
	for rows.Next() {
		var r slotRow
		if err := rows.Scan(&r.project, &r.shortID, &r.slots, &r.inUse); err == nil {
			slots = append(slots, r)
		}
	}
	attrs := []any{"workspace_id", ws, "reaped", reaped}
	for _, r := range slots {
		attrs = append(attrs, "slot_"+r.shortID, r.inUse)
		attrs = append(attrs, "slots_"+r.shortID, r.slots)
	}
	slog.InfoContext(ctx, "board: resume reconcile slot state — the post-reconcile gate arithmetic", attrs...)
}

// observeFrozenTransitions tracks the frozen-set across sweeps on the
// reconciler's own Service instance and returns this pass's
// frozen→running transitions (the resume edge). One entry per
// workspace: the first sweep it was seen frozen (the resume log's
// frozen-for duration). The state is the reconciler's own — the same
// class as the watermark (a sweep-side memory, never a scheduler).
func (s *Service) observeFrozenTransitions(frozen map[string]bool) []resumedWorkspace {
	s.frozenMu.Lock()
	defer s.frozenMu.Unlock()
	if s.frozenSeen == nil {
		s.frozenSeen = map[string]time.Time{}
	}
	var resumed []resumedWorkspace
	for ws, since := range s.frozenSeen {
		if !frozen[ws] {
			resumed = append(resumed, resumedWorkspace{id: ws, frozenFor: time.Since(since)})
			delete(s.frozenSeen, ws)
		}
	}
	for ws := range frozen {
		if _, ok := s.frozenSeen[ws]; !ok {
			s.frozenSeen[ws] = time.Now()
		}
	}
	return resumed
}

// resumeReconcileGraceOrDefault renders the chain reconcile's evidence
// grace. <= 0 DISABLES the arm entirely (the born-red control — the
// disabled posture is the pre-fix world, pinned); the default clamp is
// NOT applied here so the disabled posture stays reachable from
// hand-built configs. Production arms the 5m default through the
// config loader (board.resumeReconcileGraceSeconds →
// boardEngineConfigOf — the review r1 wiring fix; DefaultEngineConfig
// remains the test/hand-built helper).
func (c EngineConfig) resumeReconcileGraceOrDefault() time.Duration {
	return c.ResumeReconcileGrace
}
