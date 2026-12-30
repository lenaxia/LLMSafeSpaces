// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package board

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// reconciler.go — the self-healing convergence sweep (design §4.5):
//
//	RC1 lease reclaims — guarded UPDATE, NULL-lease-inclusive belt;
//	   every pass that definitively ENDS a claim (the wall-clock
//	   reclaim, the wedge verdict, the in_review persona lapse) also
//	   ABORTS the deposed session post-commit (S8, owner ruling
//	   2026-10-30: "When a lease is reclaimed, an abort should be sent
//	   to the session just to ensure it does stop") and audit-logs the
//	   deposal (action reclaim_abort: session, timestamp, the reclaim
//	   event it answers);
//	RC2 external-truth drift — pr:N anchors on in_review rows (event-fed
//	   off the watermark: only rows whose in_review transition is newer
//	   than the watermark are checked);
//	pending coupling — worker-origin auto-stage + resolution resume (lease
//	   re-armed, NO mint: the held token and its provenance flag are
//	   untouched, r11 fix);
//	RC3 dependency consistency — is_blocked recompute from the edge table
//	   (the belt beneath in-transaction maintenance);
//	RC4 epic completion net — missed terminal events from the watermark;
//	RC5 terminal immutability — never writes terminal rows (predicates +
//	   the DB stage guard are the belts).
//
// The sweep is idempotent end-to-end: every reconciler write carries a
// deterministic board_events id (reconciler:<action>:<item>:<episode>), so
// a crash between passes replays to the same state (§6 invariant 4). Each
// phase is its own transaction; a fault at any failpoint aborts only that
// phase and the next sweep converges. The reconciler is ownership-agnostic
// (§4.7): it keys on rows and tokens, never on owner identity.

const sweepScope = "default"

// boardNudgeDeliveryConcurrency bounds the concurrent sentinel-delivery
// batch inside one RC1 pass (each delivery carries a ~10s fast-fail
// window; the victims' row locks are held until commit — the batch
// collapses an N-victim stall to ~one window). The post-commit
// deposed-session abort batch below rides the same bound (no locks are
// held there, but an unbounded burst of N interrupt POSTs has no
// upside).
const boardNudgeDeliveryConcurrency = 8

// Failpoint names (the kill-test fault seams).
const (
	fpSpawnScanPre  = "spawnscan.pre"
	fpRC1Pre        = "rc1.pre"
	fpRC1Post       = "rc1.post"
	fpQuietWakePost = "quietwake.post" // the quiet-threshold wake's post-pass fault (the pins observe the pass in isolation)
	// fpPresenceDueMarkPre fires before the v3 due-mark scan's guarded
	// UPDATE (0073 §3.5, lane 2) — the kill-test seam for the
	// store-native leg's write (a fault here aborts the sweep before
	// any due-mark lands; the next sweep re-scans).
	fpPresenceDueMarkPre = "presence.due_mark.pre"
	fpPersonaPre         = "persona.pre"
	fpPersonaPost        = "persona.post"
	// fpIndexPre fires before the #2470 session-index gap sweep (the
	// kill-test seam: a fault here aborts only its phase; the next
	// sweep converges).
	fpIndexPre   = "index.pre"
	fpPhantomPre = "phantom.pre"
	// fpResumePre fires before the chain reconcile's scan (the
	// kill-test seam: a fault here aborts only its phase; the next
	// sweep converges).
	fpResumePre    = "resume.pre"
	fpDispatchPre  = "dispatch.pre"
	fpPendingPre   = "pending.pre"
	fpRC2Pre       = "rc2.pre"
	fpRC3Pre       = "rc3.pre"
	fpRC4Pre       = "rc4.pre"
	fpWatermarkPre = "watermark.pre"
	// fpNudgeReclaimCommit fires immediately BEFORE the #2129
	// delivery-failure fallback's commit — a fault here rolls the
	// overlay back exactly as a failed COMMIT would (the deferred
	// Rollback discards the same durable state), letting the
	// kill-test pin the post-commit-emission discipline on that
	// branch: nothing may be emitted or counted for a write the
	// transaction did not land.
	fpNudgeReclaimCommit = "nudge.reclaim_commit"
	fpRC1PreCommit       = "rc1.precommit" // S8: fault between the deposal recording and the commit — the abort must NOT fire on the rolled-back reclaim
	// fpRC1RenewWrite / fpRC1DeferWrite fire INSIDE the per-write
	// savepoint guard (#2420 class 2), replacing one renewal-plane
	// write attempt with the armed fault: the kill-test seam for the
	// bounded retry/backoff (the guard rolls back to the savepoint,
	// counts, backs off, re-attempts; exhaustion DEFERS the victim —
	// the outer transaction SURVIVES every fault, which is the fix's
	// whole point and what these seams let the pins prove).
	fpRC1RenewWrite = "rc1.renew_write"
	fpRC1DeferWrite = "rc1.defer_write"
)

// Renewal-plane write ops — the retry/exhaustion counters' op label
// (the two writes the #2420 class-2 guard wraps).
const (
	renewalOpRenew = "renew"
	renewalOpDefer = "defer"
)

// Reconciler is the periodic convergence sweep (default 30s cadence; the
// sweep itself is stateless between passes apart from the watermark).
type Reconciler struct {
	svc *Service
}

// NewReconciler constructs the reconciler over a Service.
func NewReconciler(pool *pgxpool.Pool, cfg EngineConfig, opts ...Option) *Reconciler {
	return &Reconciler{svc: NewService(pool, cfg, opts...)}
}

// SetEventPublisher installs the §4.6 event projection on the underlying
// service (reconciler writes publish through it).
func (r *Reconciler) SetEventPublisher(pub EventPublisher) { r.svc.SetEventPublisher(pub) }

// SetAskEpisodeSource delegates the 0073 §3.3 F2 seam to the sweep
// surface (design 0073 lane 1): the pendingCoupling's ask-episode
// consult runs INSIDE the sweep, and the reconciler owns its own
// Service instance — installing the seam on a separately-constructed
// Service (the drive service, a test fixture) reaches nothing the
// sweep reads. The production wiring and the pins install it HERE.
func (r *Reconciler) SetAskEpisodeSource(fn func(ctx context.Context, workspaceID, assigneeSession string) (int, bool)) {
	r.svc.SetAskEpisodeSource(fn)
}

// SweepResultDetail carries per-phase counters (SweepResult is the public
// summary; phases append here).

// Sweep runs one full pass. Phases: RC1 → pending coupling → RC2 → RC3 →
// RC4 net → watermark advance.
func (r *Reconciler) Sweep(ctx context.Context) (SweepResult, error) {
	var res SweepResult
	s := r.svc

	wm, err := r.readWatermark(ctx)
	if err != nil {
		return res, err
	}
	cutoff := wm
	// The sweep's high-water is captured BEFORE any phase runs (r1-C3):
	// events committed by concurrent writers DURING this sweep are
	// strictly greater than cutoff, so advancing to the pre-captured max
	// (not a post-phase re-read) never skips them — the next sweep
	// re-scans (cutoff, sweepHigh].
	sweepHigh, err := r.maxEventAt(ctx)
	if err != nil {
		return res, err
	}

	// --- #2124: the spawn-death scan (failed-fire record) ----------------
	// FIRST, before RC1 converges rows away: a claimed row past the
	// dead-claim grace whose assignee is provably gone (or never
	// turned) mints its spawn_failed event within THIS sweep of the
	// death becoming observable. Inert without the evidence seams.
	if err := s.failAt(ctx, fpSpawnScanPre); err != nil {
		return res, err
	}
	failedSpawns, err := s.spawnFireScan(ctx)
	if err != nil {
		return res, err
	}
	res.FailedSpawns = failedSpawns

	// --- 0073 lane 2: the store-native due-mark leg (§3.5) --------------
	// BEFORE RC1: authority-class presence rows that went idle after
	// the claim's advance clock mark the row's lease DUE, so RC1's NEXT
	// pass processes it through the quiet arms (nudge → ordinal →
	// verdict) — the #2065 accelerator's sweep-side twin, closing #2118
	// (board-only workspaces: no usagestream gate, no fold — detection
	// at ≤1 sweep + freshness lag). Flag-gated globally, channel-fresh
	// per workspace, harness-class filtered (pi rows never drive it),
	// idempotent with the ABI-event fast path (both may fire — the
	// due-mark's own guards arbitrate).
	if s.cfg.LadderV3 {
		if err := s.failAt(ctx, fpPresenceDueMarkPre); err != nil {
			return res, err
		}
		if err := s.presenceDueMarkScan(ctx); err != nil {
			return res, err
		}
	}

	// --- 2026-12-27: the board backpressure state ----------------------
	// BEFORE RC1: re-evaluate every tracked workspace's spawn-admission
	// verdict (a reporter that went silent reads open — the debounced
	// state clears and the hold releases) so RC1's hold reads this
	// sweep's state, and a transition's events fire at sweep cadence.
	s.SweepPressure(ctx)

	// --- RC1: lease reclaims -------------------------------------------
	if err := s.failAt(ctx, fpRC1Pre); err != nil {
		return res, err
	}
	reclaims, err := s.rc1Reclaims(ctx)
	if err != nil {
		// #2420 class 2: the WHOLE-SWEEP abort is counted, never a
		// bare log line (the pre-fix shape — one failed renewal write
		// aborted the pass and the failure was invisible on every
		// surface an operator reads). The per-write savepoint guard
		// below removes the renewal-write aborts; the residual abort
		// surface (the victims scan, the commit, the non-renewal
		// arms' writes) stays loud through this counter.
		ladderSweepAborts.Inc()
		return res, err
	}
	res.Reclaims = reclaims
	if err := s.failAt(ctx, fpRC1Post); err != nil {
		return res, err
	}

	// --- the quiet-threshold wake (the 2026-12-16 starvation leg) ------
	// AFTER the RC1 ladder (its exact complement: candidates hold LIVE
	// leases the ladder's victim scan excludes). Each wake stamps the
	// sentinel slot in its own short transaction and delivers OUTSIDE
	// any sweep transaction — the #2129 ordering, per sentinel. A
	// delivery failure reclaims through the ladder's own arm (the
	// dead-claim reaping this leg composes with the resume-time
	// reconcile), so a compute-refresh-dead claim holder never
	// outlives its first quiet wake.
	quietWakes, quietEvents, err := s.quietWakePass(ctx)
	if err != nil {
		return res, err
	}
	res.QuietWakes = quietWakes
	// POST-PASS projection (the ladder's post-commit discipline, the
	// 2026-10-30 invisible-reclaim class): the pass's stamps and
	// delivery-failure reclaims are independent short transactions —
	// already durable when the pass returns — so their lease events
	// project HERE, before any fault seam. A committed quiet-arm
	// reclaim reaches the lease-event plane (the pod-side
	// lease-reclaimed WARN included) exactly like the ladder's own.
	for _, ev := range quietEvents {
		s.emitLease(ctx, ev)
	}
	if err := s.failAt(ctx, fpQuietWakePost); err != nil {
		return res, err
	}

	// --- stage-persona claim reclaims (in_review lapse + re-arm) --------
	if err := s.failAt(ctx, fpPersonaPre); err != nil {
		return res, err
	}
	personaOut, err := s.rc1PersonaClaims(ctx)
	if err != nil {
		return res, err
	}
	res.PersonaReclaims = personaOut.applied
	if err := s.failAt(ctx, fpPersonaPost); err != nil {
		return res, err
	}
	// Post-commit (r1-C5): the re-arm mints committed above — the
	// fresh persona workers spawn only now.
	for _, n := range personaOut.spawns {
		n.fire(ctx, s)
	}

	// --- #2470: the session-index gap sweep (board-claimed sessions) --
	// The reconciler KNOWS the claims (the board's assignee ids); an
	// index gap for exactly those ids is REPARABLE here — the mint-time
	// registration (#2470 leg 1, board_spawner.go) makes it immediate,
	// this sweep makes it EVENTUAL (a missed accident path, a degraded
	// mint, a pre-fix spawn). Runs BEFORE the phantom reap: a repairable
	// gap must heal before the reap judges the claim a phantom (the
	// #2420 cascade's generation_unhealthy spam + ghost claims were
	// exactly this state level-triggered per sweep).
	if err := s.failAt(ctx, fpIndexPre); err != nil {
		return res, err
	}
	indexRepairs, err := s.rcSessionIndexRepair(ctx)
	if err != nil {
		return res, err
	}
	res.SessionIndexRepairs = indexRepairs

	// --- claim-ledger integrity: phantom reap (the 2026-12-14 finding) --
	// A live claim whose owning session does not resolve in the session
	// index is a PHANTOM — invisible to every lapse-keyed arm, holding
	// its slot and blocking the real worker for a lease lifetime. Reaped
	// here (depose-or-lapse; phantom_reap.go), the row converges through
	// the ordinary machinery (RC1 reclaim → drive re-claim through the
	// gate).
	if err := s.failAt(ctx, fpPhantomPre); err != nil {
		return res, err
	}
	reaped, err := s.rcPhantomReaps(ctx)
	if err != nil {
		return res, err
	}
	res.PhantomReaps = reaped

	// --- the worker quota's reconciliation arm (the owner's
	// 2026-12-21 ruling): the create-triggered prune's blind spot is a
	// cap LOWERED after the fact or a worker created outside the spawn
	// path — the sweep enforces the quota EVENTUALLY (oldest-first,
	// bounded bursts per sweep). ---
	evicted, err := s.rcQuotaEvictions(ctx)
	if err != nil {
		return res, err
	}
	res.QuotaEvictions = evicted

	// --- the lease→session→claim-token chain reconcile (the 2026-12-15
	// dispatch-starvation fix) --------------------------------------------
	// A live claim whose owning session shows NO live-process evidence
	// is a stale lease holder: the session-index existence vouch that
	// protected it does not survive a refresh (the index is control-
	// plane state and the boot reseed re-attests every historical
	// session), the ladder is lapse-keyed and never sees a live lease,
	// and the slot gate counts the ghost for the lease lifetime. Reaped
	// here — BEFORE the pending coupling and the dispatch drive, so the
	// resume edge's first sweep performs reap-then-feed (deliverable 2:
	// the starved window must never re-open) — the row converges through
	// the ordinary machinery (RC1 reclaim → drive re-claim through the
	// gate).
	if err := s.failAt(ctx, fpResumePre); err != nil {
		return res, err
	}
	resumeReaps, resumedWS, err := s.rcResumeReconcile(ctx)
	if err != nil {
		return res, err
	}
	res.ResumeReaps = resumeReaps
	for _, rws := range resumedWS {
		slog.InfoContext(ctx, "board: workspace resumed — the chain reconcile runs before the dispatch re-opens (the resume edge)",
			"workspace_id", rws.id, "frozen_for_seconds", int64(rws.frozenFor.Seconds()),
			"resume_reaps", rws.reaps)
	}

	// --- pending-input coupling (worker origin) ------------------------
	if err := s.failAt(ctx, fpPendingPre); err != nil {
		return res, err
	}
	staged, resumed, askLoop, err := s.pendingCoupling(ctx)
	if err != nil {
		return res, err
	}
	res.PendingStaged = staged
	res.Resumes = resumed
	res.AskLoopEscalations = askLoop

	// --- standing user-wait re-delivery (the 12-20 freeze class) -------
	// A worker-declared waitOn:'user' freezes the ladder and asks a
	// human a question; the ask's ENTRY wake is the only event it ever
	// emits, and an absent human means silence for as long as the wait
	// stands (the 2026-12-20 freeze: five days, zero events reaching
	// the manager lane). This leg re-delivers the standing question to
	// the subscription surface per window bucket — notify-only, the row
	// untouched, the exit stays the human's (the timeout bound is a
	// separate story's scope).
	rewakes, err := s.userWaitRewakes(ctx)
	if err != nil {
		return res, err
	}
	res.UserWaitRewakes = rewakes

	// --- dispatch drive (§4.4, r1-C2): the sweep backstop ---------------
	// "Event-driven with a sweep backstop": RC1's reclaims (and any work
	// the event path missed) are re-fed to workers HERE — a reclaimed
	// task never sits in backlog. Runs only with a spawn seam installed
	// (Lane 1's app wiring; without a spawner, granting would mint leases
	// nobody holds and churn reclaims every sweep).
	if err := s.failAt(ctx, fpDispatchPre); err != nil {
		return res, err
	}
	dispatched, err := s.dispatchDrive(ctx)
	if err != nil {
		return res, err
	}
	res.Dispatched = dispatched

	// --- RC2: external-truth drift (event-fed) --------------------------
	if err := s.failAt(ctx, fpRC2Pre); err != nil {
		return res, err
	}
	if s.drift != nil {
		done, review, reentry, err := s.rc2Drift(ctx, cutoff)
		if err != nil {
			return res, err
		}
		res.DriftDone, res.DriftReview, res.DriftReentry = done, review, reentry
	}

	// --- RC3: dependency consistency ------------------------------------
	if err := s.failAt(ctx, fpRC3Pre); err != nil {
		return res, err
	}
	repairs, err := s.rc3Dependencies(ctx)
	if err != nil {
		return res, err
	}
	res.DepRepairs = repairs

	// --- RC4 net: missed terminal events ---------------------------------
	if err := s.failAt(ctx, fpRC4Pre); err != nil {
		return res, err
	}
	completions, err := s.rc4Net(ctx, cutoff)
	if err != nil {
		return res, err
	}
	res.EpicCompletions = completions

	// --- RC6: terminal-archive convergence (#2265 M1) ---------------------
	// The M1 hook's backstop: every row that became terminal since the
	// watermark re-converges its session archive (idempotent verb,
	// deterministic events, census-guarded — a crash between the stage
	// commit and the hook heals here, ≤ one sweep of latency).
	if err := s.failAt(ctx, fpRC6Pre); err != nil {
		return res, err
	}
	archived, err := s.rc6TerminalArchives(ctx, cutoff)
	if err != nil {
		return res, err
	}
	res.SessionArchives = archived

	// --- watermark advance ------------------------------------------------
	if err := s.failAt(ctx, fpWatermarkPre); err != nil {
		return res, err
	}
	if err := r.advanceWatermark(ctx, cutoff, sweepHigh); err != nil {
		return res, err
	}
	return res, nil
}

// failAt runs the fault seam (kill-tests).
func (s *Service) failAt(ctx context.Context, where string) error {
	if s.failpoint == nil {
		return nil
	}
	if err := s.failpoint(where); err != nil {
		return fmt.Errorf("board: reconciler fault at %s: %w", where, err)
	}
	return nil
}

// readWatermark loads (or seeds) the incremental cursor. The seed is the
// epoch so the first sweep replays history once — drift checks are
// bounded by the in_review predicate, and the RC4 net by done events.
func (r *Reconciler) readWatermark(ctx context.Context) (time.Time, error) {
	var wm time.Time
	pool := r.svc.store.pool
	err := pool.QueryRow(ctx, `
		INSERT INTO board_sweeps (scope, last_event_at) VALUES ($1, to_timestamp(0))
		ON CONFLICT (scope) DO NOTHING
		RETURNING last_event_at`, sweepScope).Scan(&wm)
	if errors.Is(err, pgx.ErrNoRows) {
		err = pool.QueryRow(ctx, `SELECT last_event_at FROM board_sweeps WHERE scope=$1`, sweepScope).Scan(&wm)
	}
	if err != nil {
		return time.Time{}, err
	}
	return wm, nil
}

// maxEventAt reads the current max event timestamp (the sweep's
// high-water capture point). An EMPTY board_events max()s to NULL —
// coalesced to the origin watermark (to_timestamp(0), the same seed
// readWatermark mints for a fresh scope): an empty event history is
// "watermark at zero", never a failed capture (#2063 — the NULL scan
// aborted the whole sweep before any phase ran).
func (r *Reconciler) maxEventAt(ctx context.Context) (time.Time, error) {
	var t time.Time
	err := r.svc.q().QueryRow(ctx,
		`SELECT COALESCE(max(created_at), to_timestamp(0)) FROM board_events`).Scan(&t)
	return t, err
}

func (r *Reconciler) advanceWatermark(ctx context.Context, cutoff, sweepHigh time.Time) error {
	// Advance to the sweep's PRE-CAPTURED high-water (r1-C3): events
	// committed after the capture stay strictly above the watermark and
	// are re-scanned next sweep — never skipped. Monotonic (never below
	// the existing cursor).
	next := sweepHigh
	if next.IsZero() || next.Before(cutoff) {
		next = cutoff
	}
	_, err := r.svc.q().Exec(ctx, `
		UPDATE board_sweeps SET last_event_at=$2 WHERE scope=$1 AND last_event_at < $2`,
		sweepScope, next)
	return err
}

// boardBusyRenewCap bounds the busy-gate's deferral engine-wide (the
// ladder's own bound, rc1's review round 1 blocking finding): past
// this many consecutive busy-ONLY renewals in one claim epoch, Busy
// evidence is exhausted — the ladder proceeds as if busy were false,
// and S5's depose guard (depose.go) refuses on the SAME exhausted
// truth (a source latched busy-true forever must neither hold a lease
// forever nor lock the salvage lever out of the zombie row).
const boardBusyRenewCap = 3

// noAdvanceAtCap renders the #2044 heartbeat-orbit budget's state for
// one victim: atCap=true when the row's consecutive motionless
// heartbeat responses reached the configured cap AND the server-side
// forward-motion detector says the epoch never advanced (the declared
// watermark never crossed the claim mint — computed in the victims
// query, one clock domain). The belt: a row whose progress clock HAS
// crossed the mint never demotes, whatever the counter says (unreachable
// through the write discipline — motion resets the count — it guards
// drifted or hand-edited states; a mover is never wedged by the budget).
// The returned evidence prose names the budget facts the wedge event
// carries (empty when not at cap).
func noAdvanceAtCap(cap, noAdvance int, noEpochMotion bool) (atCap bool, evidence string) {
	if noAdvance < cap || !noEpochMotion {
		return false, ""
	}
	return true, fmt.Sprintf(
		"%d heartbeats without advancement (cap %d): presence-only renewal exhausted — every renewal arm demoted for this lapse, the heartbeat's own frames are presence, not reaction",
		noAdvance, cap)
}

// setWedgeEvidence records a wedge verdict's evidence prose UNLESS the
// #2044 budget already wrote its own: a wedge that closed a heartbeat
// orbit names its budget facts, not the generic default.
func setWedgeEvidence(m map[string]string, id, prose string) {
	if m[id] == "" {
		m[id] = prose
	}
}

// victim is one lease-due row the sweep locked this pass — the
// ask-half's input and the write-half's instruction (package scope since
// #2100-R4: the ladder's arms are separately testable helpers).
type victim struct {
	id, project, episode string
	failures             int32
	assignee, nudgeID    string
	shortID              string
	nudgedAt             *time.Time
	lastHeartbeat        *time.Time
	busyRenews           int32
	ws                   string
	// lastProgress is the worker-anchored progress clock
	// (last_progress_at) at scan time; progressLapsed is the
	// heartbeat-lapse arm's input, computed SERVER-SIDE in the
	// same now() clock domain as every other ladder comparison —
	// nil progress is lapsed-by-default (#2043: no evidence of
	// worker progress is no movement veto).
	lastProgress   *time.Time
	progressLapsed bool
	// #2044 (the heartbeat-orbit budget): noAdvance is the row's
	// consecutive motionless-heartbeat-response count; noEpochMotion
	// is the server-side forward-motion detector in ONE clock
	// domain — the progress clock has NOT crossed the claim mint
	// (stage_entered_at, written by every claim-path mint in the
	// same statement as the mint's last_progress_at=now(), so the
	// claim itself never reads as motion). Nil progress is
	// motionless by default. (The raw mint timestamp stays in SQL —
	// the sweep never needs it in Go.)
	noAdvance     int
	noEpochMotion bool
	// paused is the EFFECTIVE #1747 pause state at scan time, the
	// same one-predicate rule effectivePausedTx applies to writes:
	// the row itself paused, its PROJECT paused, or its EPIC paused.
	// #2100-R3: the ladder must honor it (a paused row is exempt
	// from the ladder's arms — see the decision loop).
	paused bool
	// dueMarkFresh is the #2128 fresh-due-mark predicate, computed
	// SERVER-SIDE in the scan's now() clock domain: the row is
	// lease-due, holds NO live sentinel, and its lease-due stamp is
	// younger than DueMarkObservationLag. The due-mark writes
	// lease_expires_at=now() — the stamp IS the mark's clock — and
	// ConsumeTurnEnd only marks sentinel-less rows (nudge_id IS NULL),
	// so within the lag this flags exactly the class whose observation
	// evidence may still be the parking turn's trailing frames (the
	// ~1s observation-lag masking window). The natural-expiry twin
	// (a sentinel-less row whose lease lapsed sub-second before the
	// sweep) rides the same predicate: deferring THAT renewal one
	// sweep is harmless — the row is already due — and the same
	// trailing-frames masking applies if the park coincided with the
	// lapse. false when the guard is disabled (lag=0: the predicate's
	// threshold is now(), which no victim's past stamp clears).
	dueMarkFresh bool
	// nudgeReactionSeq is the row's store-native ordinal anchor
	// (0073 §3.4, lane 2): the assignee's presence reaction_seq AT THE
	// STAMP TIME of the live sentinel, written by stampLadderNudgeTx in
	// the same short transaction as the slot. NULL = no anchor (a v2
	// stamp, a v3 stamp that found no presence row — the no-evidence
	// floor, or a pre-flip row): the v3 reaction rung never evaluates
	// an unanchored silence. Read only while the slot is live; the
	// stamp is the column's only writer and the claim mint's slot reset
	// makes stale anchors unreachable.
	nudgeReactionSeq *int64
	// The typed event-wait (event_wait_hold.go, 2026-12-27): eventWait
	// is wait_on='event' at scan time; waitSince is the wait_declared
	// audit row's timestamp (nil when it aged out); waitExpired is the
	// SERVER-SIDE bound verdict (age >= EventWaitMax, or no declaration
	// row) in the scan's now() clock domain; waitCondition is the
	// declared condition's canonical text (the audit prose).
	eventWait     bool
	waitReason    string
	waitCondition string
	waitSince     *time.Time
	waitExpired   bool
}

// outboundNudge is one ladder-nudge decision awaiting its post-commit
// delivery pass: the victim (row snapshot at scan time) plus the freshly
// minted sentinel id. The pair travels together because the delivery
// pass runs AFTER the sweep transaction commits (#2129) and needs both
// the row's facts (assignee, project, lapse attribution) and the id the
// stamp will write.
type outboundNudge struct {
	v  victim
	id string
}

// nudgeReasonFor attributes a sentinel to the ladder arm that armed
// it (#2043 R3): a lapsed row's nudge says WHY (heartbeat_lapse) —
// the ordinary quiet path stays unattributed ("").
func nudgeReasonFor(v victim) string {
	if v.progressLapsed {
		return NudgeReasonHeartbeatLapse
	}
	return ""
}

// ladderDecision is one victim's ladder verdict (the decision half's
// output vocabulary; lifted from rc1Reclaims when the per-victim arms
// were extracted — the kinds and their order are unchanged).
type ladderDecision uint8

const (
	ladderReclaim  ladderDecision = iota // wall-clock fallback (today's path)
	ladderRenew                          // observed movement / post-sentinel reaction / heartbeat response
	ladderNudge                          // quiet: send the sentinel, measure next expiry
	ladderWedge                          // sentinel positioned, nothing after it: failed
	ladderDefer                          // 0073 R4: presence-attested deferral (mid_turn / suspended_ask / stale_mid_turn)
	ladderEscalate                       // 0073: the owner question (stuck_turn / stale_presence) — never a wedge, never a re-pool
)

// ladderPass is the sweep's per-victim accumulator — the decision
// half's ENTIRE mutable state, threaded through the extracted
// per-victim arms (decideVictimV3 / decideVictimV2) and consulted by
// the write half. One pass per rc1Reclaims sweep.
type ladderPass struct {
	decisions map[string]ladderDecision
	// wedgeEvidence carries the machine verdict's WHY (the prose the
	// wedge event + S4 plane project).
	wedgeEvidence map[string]string
	// renewSource / reclaimReason carry the S4 observation plane's WHY
	// (design 0072): which rung answered alive, why a claim was
	// re-queued — the facts the lease-event sink projects post-commit.
	renewSource   map[string]string
	reclaimReason map[string]string
	// busyOnlyRenew marks victims whose renewal evidence was Busy ALONE
	// (no movement, no post-sentinel events, no heartbeat response) —
	// the renew write increments their counter; every other renewal
	// zeroes it (consecutive semantics).
	busyOnlyRenew map[string]bool
	// hbNoMotionRenew marks victims renewed by the ladder's heartbeat
	// arm whose progress clock never crossed the claim mint (#2044):
	// the renew write counts them against the no-advance budget; every
	// OTHER renewal source zeroes it (movement/busy/reaction imply
	// worker activity — activity between heartbeat cycles is the
	// healthy shape the budget must never bound).
	hbNoMotionRenew map[string]bool
	// escalateOrigin / escalateReason carry the v3 owner-question
	// dress (0073 §7): which pending_input origin the escalation parks
	// the row under and the wait_reason prose board_health renders.
	escalateOrigin map[string]string
	escalateReason map[string]string
	// activityEvidence carries a session_active deferral's WHY (the
	// 2026-12-27 wedge veto — session_activity.go): the signal that
	// proved the session was executing, written to the defer audit row.
	activityEvidence map[string]string
	// outbound is the post-commit nudge queue (#2129).
	outbound []outboundNudge
}

func newLadderPass(n int) *ladderPass {
	return &ladderPass{
		decisions:        make(map[string]ladderDecision, n),
		wedgeEvidence:    make(map[string]string, n),
		renewSource:      make(map[string]string, n),
		reclaimReason:    make(map[string]string, n),
		busyOnlyRenew:    make(map[string]bool, n),
		hbNoMotionRenew:  make(map[string]bool, n),
		escalateOrigin:   make(map[string]string, n),
		escalateReason:   make(map[string]string, n),
		activityEvidence: make(map[string]string, n),
	}
}

// send arms the sentinel for one victim (the decision half's nudge
// verb): the outbound queue the post-commit pass delivers, the
// decision the write loop dispatches on, the counter. Extracted
// verbatim from rc1Reclaims's closure.
func (p *ladderPass) send(v victim) string {
	id := uuidNew()
	p.outbound = append(p.outbound, outboundNudge{v: v, id: id})
	p.decisions[v.id] = ladderNudge
	ladderNudges.Inc()
	return id
}

// renewalWriteRetry carries ONE renewal-plane write through its
// bounded savepoint retry budget (#2420 class 2 — the #2043/#2128
// decision layers' transport underside). Pre-fix, one faulted write
// (lock contention, statement timeout, connection drop) propagated
// straight up and aborted the ENTIRE sweep transaction — every
// renewal, nudge, and reclaim decision in the pass discarded, the
// failure a bare log line, and sustained PG contention silently
// collapsed the effective renewal rate (the measured "renewals dropped
// under load" class). The guard's contract:
//
//   - Each attempt runs inside its own SAVEPOINT (pgx nested tx): a
//     fault rolls back to it — the outer transaction keeps every
//     other victim's work, the victims' FOR UPDATE locks stay held
//     (never released mid-sweep), and the sweep continues.
//   - Between attempts: the retry counter ticks and the write backs
//     off (RenewalWriteRetryBackoff, clamped ≤1s — the sweep holds
//     row locks while it waits, so the pause is a bounded micro-pause,
//     never a lock-holding storm).
//   - The budget (RenewalWriteAttempts, clamped [1..8], default 3)
//     bounds the whole loop: exhaustion is LOUD — the exhausted
//     counter ticks, the operator-facing warn logs — and the CALLER
//     DEFERS the victim (held: no write, no nudge, no wedge, no
//     attempt burn; re-decided next sweep with evidence
//     re-consulted). The error returned is the caller's
//     exhaustion-hold signal, never a sweep abort.
//
// The armed failpoint (fp) replaces one attempt's write with the
// injected fault AFTER the savepoint opens — the kill-test seam that
// lets the pins prove the outer transaction survives the fault
// (rc1.renew_write / rc1.defer_write).
func (s *Service) renewalWriteRetry(ctx context.Context, tx pgx.Tx, op, fp string, write func(ctx context.Context, sp pgx.Tx) error) error {
	budget := s.cfg.renewalWriteAttemptsOrDefault()
	backoff := s.cfg.renewalWriteBackoffOrDefault()
	var werr error
	for attempt := 1; attempt <= budget; attempt++ {
		var sp pgx.Tx
		sp, werr = tx.Begin(ctx) // the SAVEPOINT: the fault rolls back to it, the sweep tx survives
		if werr == nil {
			if ferr := s.failAt(ctx, fp); ferr != nil {
				werr = ferr // the armed fault replaces this attempt's write (the kill-test seam)
			} else if werr = write(ctx, sp); werr == nil {
				werr = sp.Commit(ctx) // RELEASE SAVEPOINT — the attempt landed
			}
			if werr != nil {
				_ = sp.Rollback(ctx) // ROLLBACK TO SAVEPOINT — the outer tx keeps every other victim's work
			}
		}
		if werr == nil {
			return nil
		}
		if attempt >= budget {
			break
		}
		if ctx.Err() != nil {
			break // the sweep is dying (deadline/cancel); no retry can land
		}
		renewalWriteRetries.WithLabelValues(op).Inc()
		select {
		case <-ctx.Done():
		case <-time.After(backoff):
		}
	}
	renewalWriteExhausted.WithLabelValues(op).Inc()
	slog.WarnContext(ctx, "board: renewal-plane write exhausted its retry budget — victim DEFERRED (held; re-decided next sweep)",
		"op", op, "attempts", budget, "backoff", backoff.String(), "err", werr.Error())
	return werr
}

// holdVictimDeferred is the exhaustion-hold's S4 projection (#2420
// class 2): the sweep decided to act on the victim but the renewal
// plane could not carry the write, so the victim is HELD — no write,
// no nudge, no wedge, no attempt burn; the next sweep re-decides with
// evidence re-consulted. Projected POST-COMMIT as the typed
// lease.{task}.deferred event (kind=deferred, reason=renewal_write_
// exhausted) beside the exhausted/retry counters — the failure is a
// DECISION, projected, counted, audited — never a vanishing.
func holdVictimDeferred(v victim, source string) LeaseEvent {
	return LeaseEvent{
		Kind: LeaseEventDeferred, TaskID: v.id, TaskShortID: v.shortID,
		ProjectID: v.project, Assignee: v.assignee,
		Source: source, Reason: LeaseReasonRenewalExhausted,
		FailureCount: v.failures,
	}
}

// rc1Reclaims reclaims every lapsed in_progress row: guarded UPDATE
// (stage predicate re-checked at write time; SKIP LOCKED lets concurrent
// sweeps divide the work), attempts untouched (the increment belongs to
// the next claim), deterministic episode event ids.
//
// The suspension freeze (suspend.go) runs BEFORE the ladder: a victim
// whose project targets a SUSPENDED workspace is renewed in place (no
// observation, no nudge, no attempt increment) — the 2026-11-13/14
// incident's structural fix. Everything else is today's ladder.
//
//nolint:funlen // the RC1 pass is ONE transactional decide+write sweep — the ladder's decision rungs and the renewal plane's write arms share the transaction's lock scope; decomposing it would scatter the decide/write correspondence the #2420 class-2 guard (and the #2129/#2100 discipline) depends on
func (s *Service) rc1Reclaims(ctx context.Context) (int, error) {
	tx, err := s.store.pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var pending []Event
	var deposed []deposedWorker
	// #2265 M1: the wedge verdict's archive candidates (fired
	// post-commit beside the deposed aborts — after the claim is
	// DURABLY terminal, never a rolled-back one).
	var archives []sessionArchive

	rows, err := tx.Query(ctx, `
		SELECT t.id, t.project_id, COALESCE(t.lease_expires_at::text, 'null'), t.failure_count,
			COALESCE(t.assignee_session,''), COALESCE(t.nudge_id,''), COALESCE(t.short_id,''),
			t.nudged_at, t.last_heartbeat_at, t.busy_renews,
			t.last_progress_at,
			(t.last_progress_at IS NULL
				OR t.last_progress_at < now() - make_interval(secs=>$1::float8)),
			t.no_advance_renews,
			(t.last_progress_at IS NULL OR t.last_progress_at <= t.stage_entered_at),
			COALESCE(p.target_workspace_id::text, ''),
			(t.paused OR COALESCE(p.paused, false) OR e.status = 'paused'),
			-- #2128: the fresh-due-mark predicate, server-side in this
			-- transaction's now() clock domain (the same discipline as
			-- progressLapsed above — no cross-clock comparison). A NULL
			-- stamp is never fresh (the NULL-lease belt predates
			-- due-marks entirely); a live sentinel is never fresh
			-- (ConsumeTurnEnd only marks sentinel-less rows, so a
			-- fresh mark implies no sentinel — the scan-time predicate
			-- is the write-time WHERE belt's twin); lag=0 degenerates
			-- the threshold to now(), which no victim's past stamp
			-- clears: the disabled posture is inert in the scan too.
			(t.lease_expires_at IS NOT NULL
				AND t.nudge_id IS NULL
				AND t.lease_expires_at > now() - make_interval(secs=>$2::float8)),
			t.nudge_reaction_seq,
			-- 2026-12-27 (event_wait_hold.go): the typed event-wait's
			-- facts. The declaration's own audit row (wait_declared,
			-- minted in the SAME transaction as the wait_on write) is
			-- the wait's clock; expiry is judged here, in this
			-- transaction's now() clock domain. A missing declaration
			-- row (aged out of board_events) is EXPIRED: an unmeasurable
			-- wait is never an unbounded one.
			(t.wait_on IS NOT DISTINCT FROM 'event'),
			COALESCE(t.wait_reason, ''),
			COALESCE(wd.cond, ''),
			wd.since,
			(wd.since IS NULL OR wd.since <= now() - make_interval(secs=>$3::float8))
		FROM tasks t
		LEFT JOIN projects p ON p.id = t.project_id
		JOIN epics e ON e.id = t.epic_id
		LEFT JOIN LATERAL (
			SELECT be.created_at AS since, be.payload->'condition'->>'text' AS cond
			FROM board_events be
			WHERE t.wait_on = 'event'
			  AND be.project_id = t.project_id AND be.item_kind = 'task'
			  AND be.item_id = t.id AND be.action = 'wait_declared'
			ORDER BY be.created_at DESC LIMIT 1
		) wd ON true
		WHERE t.stage='in_progress' AND NOT t.pending_input
		  AND (t.lease_expires_at IS NULL OR t.lease_expires_at < now())
		FOR UPDATE OF t SKIP LOCKED`,
		s.cfg.HeartbeatLapseThreshold.Seconds(),
		s.cfg.dueMarkObservationLagOrDefault().Seconds(),
		s.cfg.eventWaitMaxOrDefault().Seconds())
	if err != nil {
		return 0, err
	}
	var victims []victim
	for rows.Next() {
		var v victim
		if err := rows.Scan(&v.id, &v.project, &v.episode, &v.failures, &v.assignee, &v.nudgeID, &v.shortID,
			&v.nudgedAt, &v.lastHeartbeat, &v.busyRenews, &v.lastProgress, &v.progressLapsed,
			&v.noAdvance, &v.noEpochMotion, &v.ws, &v.paused, &v.dueMarkFresh, &v.nudgeReactionSeq,
			&v.eventWait, &v.waitReason, &v.waitCondition, &v.waitSince, &v.waitExpired); err != nil {
			rows.Close()
			return 0, err
		}
		victims = append(victims, v)
	}
	rows.Close()

	// The sweep's own entry count (#2061/#2065 R6): every row the
	// lease-due scan discovered this pass is a ladder entry the
	// backstop owns — including rows the turn-end event path
	// pre-marked (they arrive here one cycle after trigger=event
	// stamps them, by design). Counted at the scan, before the freeze
	// arm renews the suspended subset away: the discovery IS the
	// entry, whatever arm then processes it. The pair with
	// trigger=event makes the event path's share of ladder entries
	// visible per scrape (the adoption signal).
	dueMarksByTrigger.WithLabelValues(DueMarkTriggerSweepLapse).Add(float64(len(victims)))

	// --- the suspension freeze (suspend.go, FIRST) ----------------------
	// One snapshot for the whole pass; POSITIVE evidence only (a
	// workspace the source cannot see is NOT suspended — the honest
	// lapse path keeps running for it). Frozen victims never reach the
	// ladder: no observation consult, no sentinel, no verdict — the
	// row is renewed and leaves the victim set until the suspension
	// outlasts the next window (≈2 writes/day/row).
	applied := 0
	frozen := s.suspendSnapshot(ctx)
	// freezeOut carries the freeze's S4 renewal decisions — emitted
	// strictly POST-COMMIT with the ladder's leaseOut (the sink never
	// projects a decision the transaction rolled back).
	var freezeOut []LeaseEvent
	if len(frozen) > 0 {
		for i := len(victims) - 1; i >= 0; i-- {
			if !frozen[victims[i].ws] {
				continue
			}
			v := victims[i]
			tag, err := tx.Exec(ctx, freezeLeaseSQL, v.id, s.cfg.LeaseDuration.Seconds(), StageInProgress)
			if err != nil {
				return 0, err
			}
			if tag.RowsAffected() == 0 {
				// The stage guard lost the race (the row moved between
				// the locked scan and this write — possible only via a
				// superseding writer on a replica's stale lock): no
				// phantom renewal, no event (the sibling arms'
				// converged-by-them discipline).
				continue
			}
			freezeOut = append(freezeOut, LeaseEvent{
				Kind: LeaseEventRenewed, TaskID: v.id, TaskShortID: v.shortID, ProjectID: v.project,
				Assignee: v.assignee, Source: RenewSourceSuspended, FailureCount: v.failures,
			})
			applied++
			victims = append(victims[:i], victims[i+1:]...)
		}
	}

	// --- the channel-down freeze (0073 §8.1, lane 3) ---------------------
	// The lane-3 re-route (the #2151 design review's amendment 1): a
	// workspace whose presence channel row EXISTS and is STALE has a
	// publisher the platform PROVABLY lost — its victims are FROZEN
	// (renew-in-place, source=channel_down, the same write shape and
	// lastBeat-keyed audit id lane 1's watchdog mints, so the two
	// writers compose idempotently) and never reach the ladder's quiet
	// arms. This lane's deletions are process-GLOBAL (the v2 arms'
	// production inputs die with the hub's cursors/marks), so
	// "stale-channel runs today's graph verbatim" no longer holds —
	// the freeze is what holds instead: agentd-down + lease expiry ⇒
	// FREEZE, never a wedge on a worker the platform cannot observe.
	// The 2h ChannelDownEscalation (origin stale_presence) stays the
	// watchdog's arm. A workspace with NO channel row is the
	// feature-off shape (never published), not down: its rows take
	// the ladder honestly. Positive evidence only — an unreadable
	// channel consult freezes nothing.
	sys := Actor{Kind: ActorSystem, Surface: SurfaceReconciler}
	// #2535 fix: txQ{tx} rides this transaction's own connection
	// instead of acquiring a second one from the same board pool
	// while this Begin() (above) already holds a connection.
	if staleCh := s.stalePresenceChannelsQ(ctx, txQ{tx}, victims); len(staleCh) > 0 {
		for i := len(victims) - 1; i >= 0; i-- {
			ch := staleCh[victims[i].ws]
			if ch == nil {
				continue
			}
			v := victims[i]
			tag, err := tx.Exec(ctx, `
				UPDATE tasks SET lease_expires_at=now()+make_interval(secs=>$2::float8), updated_at=now()
				WHERE id=$1 AND stage='in_progress' AND claim_token IS NOT NULL AND NOT paused`,
				v.id, s.cfg.LeaseDuration.Seconds())
			if err != nil {
				return 0, err
			}
			if tag.RowsAffected() == 0 {
				continue // raced a concurrent writer: converged by them
			}
			// One audit row per task per channel-down episode (the
			// watchdog's own lastBeat-keyed id — whichever writer lands
			// first, the second's ON CONFLICT is a no-op).
			age := time.Since(ch.LastBeatAt).Round(time.Second)
			evt, err := recordEventTx(ctx, tx, v.project,
				fmt.Sprintf("reconciler:channelfreeze:%s:%d", v.id, ch.LastBeatAt.Unix()),
				"presence_freeze", "task", v.id, sys, map[string]any{
					"task_id":      v.id,
					"source":       RenewSourceChannelDown,
					"channel_age":  age.String(),
					"last_beat_at": ch.LastBeatAt.UTC().Format(time.RFC3339),
				})
			if err != nil {
				return 0, err
			}
			if evt.ID != "" {
				pending = append(pending, evt)
			}
			leaseRenewalsBySource.WithLabelValues(RenewSourceChannelDown).Inc()
			freezeOut = append(freezeOut, LeaseEvent{
				Kind: LeaseEventRenewed, TaskID: v.id, TaskShortID: v.shortID, ProjectID: v.project,
				Assignee: v.assignee, Source: RenewSourceChannelDown, FailureCount: v.failures,
			})
			applied++
			victims = append(victims[:i], victims[i+1:]...)
		}
	}

	// --- the backpressure hold (pressure_hold.go, 2026-12-27) ----------
	// A victim whose workspace is under DEBOUNCED backpressure is
	// renewed in place and never reaches the ladder (starvation is not
	// a wedge); every other victim's heartbeat-lapse verdict excludes
	// the pressured time from its progress clock's age.
	victims, holdPending, holdOut, holdApplied, err := s.applyPressureHold(ctx, tx, victims, time.Now())
	if err != nil {
		return 0, err
	}
	pending = append(pending, holdPending...)
	freezeOut = append(freezeOut, holdOut...)
	applied += holdApplied

	// --- the event-wait hold (event_wait_hold.go, 2026-12-27) ----------
	// A victim carrying an ACTIVE typed event-wait (board_wait
	// {waitOn:'event'}, younger than EventWaitMax) is renewed in place
	// and never reaches the ladder: a worker that declared what it is
	// waiting on is neither lapsed, nudged, wedged, nor escalated
	// stuck_turn. Past the bound the wait escalates the owner question
	// (wait expired, claim HELD). Runs AFTER the backpressure hold: a
	// pressured victim is held there first and never gets here.
	victims, ewPending, ewOut, ewApplied, err := s.applyEventWaitHold(ctx, tx, victims)
	if err != nil {
		return 0, err
	}
	pending = append(pending, ewPending...)
	freezeOut = append(freezeOut, ewOut...)
	applied += ewApplied

	// --- the v3 coverage partition (design 0073 lane 2, §11 F8) --------
	// Per workspace: the flag AND a fresh presence channel decide which
	// graph a victim takes. v3 victims NEVER consult the exhaust legs
	// (the three-legs composition is REPLACED by the presence consult —
	// §3.4); v2 victims and every not-yet-frozen workspace run the
	// v2 graph. The v3-on/publisher-off skew cannot reach the ladder's
	// quiet arms at all: a stale channel froze the row above, and a
	// fresh channel with no rows falls to the v2 arms + the busy belt
	// (never the 2026-10-29 mid-tool false-wedge).
	// #2535 fix: txQ{tx} rides this transaction's own connection
	// instead of a second acquire from the same board pool this
	// Begin() already holds a connection on.
	v3Active, v3Rows, v2Victims := s.ladderV3PartitionQ(ctx, txQ{tx}, victims)

	// --- the seamless-lease ladder (000050) ------------------------------
	// Observe FIRST; the wall-clock reclaim below is the fallback for
	// evidence-LESS rows only. Renewals/nudges/wedges write no overlay
	// and no transition-row churn; the ladder's decisions are idempotent
	// under re-sweep (a raced victim simply re-decides next sweep).
	lives := s.lives
	if lives == nil {
		lives = NilLiveness{}
	}
	observations := lives.ObserveAssignees(ctx, SessionObservations{Refs: ladderRefs(v2Victims)})
	// boardBusyRenewCap bounds the busy-gate's deferral (review round
	// 1's blocking finding): a source latched busy-true forever (dead
	// pod + stalled recreation keeps the gate's truth stale) must not
	// renew a lease forever. busy_renews counts CONSECUTIVE busy-ONLY
	// renewals in one claim epoch — at the cap the ladder stops
	// honoring Busy and the row falls through to the ordinary quiet
	// arms (nudge, then verdict) as if busy were false. Legitimate
	// mid-turn shapes never approach it: the harness timebox bounds a
	// turn and the next tool call's PART_START is movement evidence
	// (which RESETS the count).
	//
	// The per-victim accumulator (decision maps + the outbound nudge
	// queue — ladderPass): threaded through the extracted arms
	// (decideVictimV3 / decideVictimV2) and consulted by the write
	// half below.
	p := newLadderPass(len(victims))
	for _, v := range victims {
		p.decisions[v.id] = ladderReclaim
		if reason := ladderLapseReason(v); reason != "" {
			// A row no arm may touch this sweep. PAUSED (#2100-R3): the
			// scan has always carried paused rows — pause.go's
			// documented LAPSE-not-freeze accounting makes the requeue
			// to backlog where the paused flag parks the row — but the
			// ladder itself carried no pause predicate, so paused rows
			// kept taking their nudge/renew arms (the prod shape: a
			// paused probe renewed every ~45m for 2.5 days, every
			// renewal invisible). The HALT directive already stopped
			// the worker, so asking it whether it is alive is moot:
			// skip every arm and lapse at expiry. Or IDENTITY-LESS: no
			// one to observe or nudge — the honest wall-clock path.
			p.reclaimReason[v.id] = reason
			continue
		}
		// The v3 graph (0073 §7, lane 2): the presence consult REPLACES
		// the three-exhaust-legs composition for this victim (the
		// coverage gate said v3-active above). decideV3 is pure — every
		// store effect is the write half's below. The deferral and
		// escalation outcomes are v3-only decision kinds; renew/nudge/
		// wedge/reclaim land in the SHARED write half with the v3
		// semantics (the strike widening, the F4 routing) applied by
		// what the pass carries here.
		if v3Active[v.ws] {
			var row *PresenceRow
			if r, ok := v3Rows[v.ws][v.assignee]; ok {
				row = &r
			}
			s.decideVictimV3(ctx, p, v, row)
			// The 2026-12-27 session-activity veto: a wedge verdict on
			// an executing session never lands (session_activity.go).
			s.vetoWedgeOnSessionActivity(ctx, p, v, row)
			continue
		}
		o, ok := observations[v.assignee]
		s.decideVictimV2(ctx, txQ{tx}, p, v, o, ok && o.Observed)
		s.vetoWedgeOnSessionActivity(ctx, p, v, nil)
	}

	// #2129 — the delivery moved OUT of this transaction (see
	// deliverLadderNudges, called after the commit below). The old
	// in-transaction delivery held every victim's FOR UPDATE lock for
	// the whole bounded-delivery batch (~10s) and — worse — delivered
	// each sentinel while the row's nudge slot was still UNCOMMITTED:
	// the heartbeat handler's response-arm predicate evaluates against
	// committed state, so a response within that window found no live
	// slot and landed in the ADVISORY arm (issue #2129, probe A: three
	// "no active lease nudge" responses to a nudge that was live in the
	// worker's session the whole time; a rolled-back sweep stranded the
	// delivered sentinel with no slot at all). The post-commit pass
	// stamps the slot FIRST, in its own short transaction, and only
	// then delivers — the response arm by causality.

	// leaseOut collects the S4 observation-plane decisions (design
	// 0072): emitted strictly POST-COMMIT so the sink never projects a
	// decision the transaction rolled back.
	var leaseOut []LeaseEvent
	leaseEvt := func(v victim, kind string) LeaseEvent {
		return LeaseEvent{
			Kind: kind, TaskID: v.id, TaskShortID: v.shortID, ProjectID: v.project,
			Assignee: v.assignee, FailureCount: v.failures,
		}
	}
	for _, v := range victims {
		switch p.decisions[v.id] {
		case ladderRenew:
			// Renewal: extend the lease, clear the nudge slot. NO
			// transition, NO overlay. busy_renews carries the
			// consecutive busy-ONLY count (the cap's input): +1 when
			// Busy alone renewed, 0 when stronger evidence did.
			// no_advance_renews carries the heartbeat-orbit budget the
			// same way (#2044): +1 only when the ladder's heartbeat arm
			// renewed a row whose progress never crossed the mint, 0
			// for every activity-backed renewal.
			//
			// #2043 two-clock split: the renewal stamps last_renewed_at
			// (the RENEWAL clock) and NEVER last_progress_at — a
			// platform extension of the lease is not worker progress,
			// and conflating them was the 2026-11-15 incident (each
			// renewal deferred wedge detection by a full lease window,
			// indefinitely). last_progress_at is WORKER-anchored and the
			// CLAIM MINT is its only writer in an epoch: the heartbeat
			// response no longer writes it (it wrote the client stamp,
			// which posed as epoch motion and voided the #2044 budget —
			// the v0.44.19 no-advance defect).
			//
			// #2100-R4 AUDITABILITY (this arm's blind spot, closed): the
			// ladder used to renew SILENTLY — no audit row, and the
			// per-source renewal counters were engine-process-local
			// with no external surface — so the 2.5-day zombie (probe
			// task 615a8cf1: ~40 renewals, zero nudges, zero events) was
			// invisible on every surface an operator reads. One
			// board_events row per renewal is the cheap, attributable
			// fix: renewals are rate-bounded by the lease itself (one
			// per expiry sweep, ~2/day/row at the 45m default — the same
			// order as the nudge/reclaim rows the trail already carries
			// per lapse cycle), so the "renewals never flood the trail"
			// premise behind the silence does not survive contact with
			// the ladder's own cadence. Id-based on the expiry the
			// renewal REPLACED (v.episode): deterministic, unique per
			// renewal cycle (the write moves lease_expires_at, so the
			// next lapse keys differently), and re-sweep-idempotent via
			// ON CONFLICT DO NOTHING.
			// The v3 renewal quantum (R1's response-quantum rule, the
			// F9-widened motionless-R3 twin): a motionless renewal
			// under v3 extends by the MEASURE window, not the lease —
			// the orbit costs cap × window (matrix rows 1-2), never cap
			// × (lease + window). v2 rows and every advanced renewal
			// keep the full lease window.
			renewFor := s.cfg.LeaseDuration
			if v3Active[v.ws] && p.hbNoMotionRenew[v.id] {
				renewFor = s.cfg.nudgeMeasureWindowOrDefault()
			}
			// #2420 class 2: the write runs inside the per-write
			// savepoint guard — a faulted renewal write retries with
			// bounded backoff (the sweep transaction survives every
			// fault) and exhaustion DEFERS the victim loudly (held,
			// re-decided next sweep), never the pre-fix whole-sweep
			// abort (`return 0, rerr`) that discarded every decision
			// in the pass and logged a bare line.
			var evt Event
			var landed bool
			rerr := s.renewalWriteRetry(ctx, tx, renewalOpRenew, fpRC1RenewWrite,
				func(ctx context.Context, sp pgx.Tx) error {
					var err error
					evt, landed, err = s.applyRenewTx(ctx, sp, sys, v, p.renewSource[v.id],
						p.busyOnlyRenew[v.id], p.hbNoMotionRenew[v.id], renewFor)
					return err
				})
			if rerr != nil {
				// LOUD exhaustion: the victim is HELD (no write, no
				// nudge, no wedge, no attempt burn — re-decided next
				// sweep), projected as the typed deferred event beside
				// the exhausted counter. The S4 source names the rung
				// that DECIDED the renewal; the reason names the
				// transport failure that held it.
				leaseOut = append(leaseOut, holdVictimDeferred(v, p.renewSource[v.id]))
				continue
			}
			if !landed {
				// The stage guard lost the race: nothing written, no
				// event, no counter — converged by the superseding
				// writer (the freeze arm's discipline).
				continue
			}
			if evt.ID != "" {
				// Landed but already on the trail (a re-swept decision):
				// the write and the counter stand, only the publish is
				// skipped.
				pending = append(pending, evt)
			}
			leaseRenewalsBySource.WithLabelValues(p.renewSource[v.id]).Inc()
			ev := leaseEvt(v, LeaseEventRenewed)
			ev.Source = p.renewSource[v.id]
			leaseOut = append(leaseOut, ev)
			applied++
			continue
		case ladderNudge:
			// #2129: NO write in this transaction. The nudge arm's
			// stamp+delivery moved to the POST-COMMIT pass
			// (deliverLadderNudges below): the slot must be committed
			// BEFORE the sentinel is delivered (a response can only be
			// caused by a delivery, so it must always arrive after the
			// slot is visible — the response arm by causality), and a
			// sweep whose transaction fails must not deliver anything.
			// The row leaves this transaction exactly as the scan found
			// it — expired, quiet, slot empty — and the pass stamps
			// nudge_id/nudged_at plus the measure-window extension in
			// its own short transaction, delivers, then records the
			// audit row. The sweep stays honest if it dies between the
			// two: no slot, no sentinel, the next sweep re-decides.
			continue
		case ladderDefer:
			// R4 DEFERRAL (0073 §1/§3.3, the freeze-write shape): the
			// presence row attests the session mid-activity (mid_turn /
			// suspended_ask) or unmeasured-but-protected (stale
			// mid_turn) — lease-HOLDING, not liveness proof. Renew in
			// place; the nudge slot SURVIVES (a delivered sentinel
			// queues in the mid-turn session and is answered at the
			// boundary — the worker's response finds the live slot;
			// this is the per-session freeze, never the
			// workspace-suspension shape that clears slots); the
			// counters are untouched (a deferral's bounds are
			// freshness/ceiling, not the #2044 strike budget) — EXCEPT
			// the busy belt (lane 3): its bound is the busy cap, so
			// the belt write counts busy_renews like the old
			// busy_gate renewal did (a source latched busy-true-forever
			// exhausts it in 3). One audit row per deferral cycle (the
			// episode-keyed deterministic id — the renewal arm's
			// #2100-R4 discipline, ~2 rows/day while the state holds).
			// NO silent renewal exists in either graph: every
			// deferral names its source. (The write is
			// applyLadderDeferTx in ladder_v3.go.)
			var deferRow *PresenceRow
			if wsRows, ok := v3Rows[v.ws]; ok {
				if r, ok := wsRows[v.assignee]; ok {
					deferRow = &r
				}
			}
			// #2420 class 2: the defer write rides the same per-write
			// savepoint guard as the renewal (it is the same renewal
			// plane — a faulted applyLadderDeferTx aborted the whole
			// sweep pre-fix); exhaustion DEFERS the victim loudly.
			var evt Event
			var landed bool
			derr := s.renewalWriteRetry(ctx, tx, renewalOpDefer, fpRC1DeferWrite,
				func(ctx context.Context, sp pgx.Tx) error {
					var err error
					evt, landed, err = s.applyLadderDeferTx(ctx, sp, sys, v, p.renewSource[v.id], deferRow, p.busyOnlyRenew[v.id], p.activityEvidence[v.id])
					return err
				})
			if derr != nil {
				// LOUD exhaustion: the victim is HELD (no write, no
				// nudge, no wedge, no attempt burn — re-decided next
				// sweep), projected as the typed deferred event beside
				// the exhausted counter.
				leaseOut = append(leaseOut, holdVictimDeferred(v, p.renewSource[v.id]))
				continue
			}
			if !landed {
				continue // raced a concurrent writer: converged by them
			}
			pending = append(pending, evt)
			// The S4 projection splits by WHY the decision was held: a
			// consult-degraded deferral is a FAILURE hold (the
			// platform could not measure the session — the R4 write
			// renewed the lease in place, but the DECISION is
			// postponed, never a liveness attestation), so it
			// projects kind=deferred with the typed reason; every
			// evidence-backed deferral (mid_turn / suspended_ask /
			// stale_mid_turn / busy_belt) stays the renewed-with-source
			// freeze shape.
			if p.renewSource[v.id] == RenewSourceConsultDegraded {
				ev := leaseEvt(v, LeaseEventDeferred)
				ev.Source = p.renewSource[v.id]
				ev.Reason = LeaseReasonConsultDegraded
				leaseOut = append(leaseOut, ev)
			} else {
				ev := leaseEvt(v, LeaseEventRenewed)
				ev.Source = p.renewSource[v.id]
				leaseOut = append(leaseOut, ev)
			}
			applied++
			continue
		case ladderEscalate:
			// The v3 OWNER QUESTION (0073 §§3.3/7): stuck_turn (the F4
			// rule — a tool-answered sentinel whose renewal the
			// advance-lapse or the #2044 cap suppressed; the ceiling —
			// a turn past MidTurnCeiling) or stale_presence
			// (MidTurnStaleEscalation). Park the row: pending_input +
			// the origin + the dress; the claim token, stage, lease,
			// assignee, and provenance flag are all untouched — an
			// owner question HOLDS the claim (flagged rows are never
			// sweep victims), never kills it, never re-pools it. Never
			// silent: the audit row, the counter, and
			// board_health.pending_input_by_origin all carry it (the
			// #2124 lesson — escalations are visible or they are
			// redesigns). (The write is applyLadderEscalateTx in
			// ladder_v3.go.)
			evt, landed, xerr := s.applyLadderEscalateTx(ctx, tx, sys, v, p.escalateOrigin[v.id], p.escalateReason[v.id])
			if xerr != nil {
				return 0, xerr
			}
			if !landed {
				continue // already escalated (stable) or raced: nothing to write
			}
			pending = append(pending, evt)
			applied++
			continue
		case ladderWedge:
			// WEDGE VERDICT: the sentinel is positioned in the session's
			// event order and NOTHING follows it — even a thinking model
			// emits a turn-start; this is a machine verdict, not a
			// guess (000050). Failed + evidence; rearm is the exit.
			//
			// #2203 (the soak's F1, the wait-freeze contract): the
			// verdict's write belt re-checks the row's wait state — a
			// row in a DECLARED user-wait (pending_input) is immune to
			// the wedge clock, whatever the scan saw. The victims scan
			// excludes flagged rows, so the belt is the contract stated
			// at the site that owns the verdict (the post-scan writes
			// #2129 opened — the nudge stamp, this verdict's raced
			// window — re-check the flag the same way); a guard miss
			// converges by the wait's own exits, never by ours.
			tag, err := tx.Exec(ctx, `
				UPDATE tasks SET stage='failed', stage_entered_at=now(),
					pending_origin='escalated', pending_input=false, wait_on=NULL, wait_reason=NULL,
				nudge_id=NULL, nudged_at=NULL, last_heartbeat_at=NULL,
				busy_renews=0, no_advance_renews=0,
				claim_token=NULL, claim_admission=NULL, admission_queued_at=NULL, lease_expires_at=NULL, assignee_session=NULL, implementer_session=NULL,
					claim_incremented_attempts=false, claim_persona=NULL,
					last_attempt_failed=true, failure_count=failure_count+1, last_failure_at=now()
				WHERE id=$1 AND stage='in_progress' AND NOT pending_input`, v.id)
			if err != nil {
				return 0, err
			}
			if tag.RowsAffected() == 0 {
				continue
			}
			ladderWedges.Inc()
			if err := writeTransition(ctx, txQ{tx}, v.id, StageInProgress, StageFailed, "", sys); err != nil {
				return 0, err
			}
			evt, err := recordEventTx(ctx, tx, v.project, "reconciler:wedge:"+v.id+":"+v.nudgeID, "wedge",
				"task", v.id, sys,
				map[string]any{"task_id": v.id, "nudge_id": v.nudgeID, "verdict": "wedge",
					"evidence": p.wedgeEvidence[v.id],
					// #2044 budget facts: the wedge that closed a
					// heartbeat orbit carries its cycle count + configured
					// cap (the salvage-pointer prose downstream renders
					// them; non-budget wedges carry the zeroed row).
					"no_advance_renews": v.noAdvance, "no_advance_cap": s.cfg.NoAdvanceHeartbeatCap})
			if err != nil {
				return 0, err
			}
			pending = append(pending, evt)
			ev := leaseEvt(v, LeaseEventWedged)
			ev.NudgeID = v.nudgeID
			ev.Evidence = p.wedgeEvidence[v.id]
			ev.FailureCount = v.failures + 1
			leaseOut = append(leaseOut, ev)
			// S8: the wedge verdict definitively ends the claim — the
			// deposed session is aborted post-commit (belt-and-suspenders
			// on the verdict: "believed silent" is not "stopped", and a
			// wedged generation may still be holding pod resources).
			if d, aevt, ok, derr := s.deposeTx(ctx, tx, v.project, v.id, v.episode, v.assignee,
				"reconciler:wedge:"+v.id+":"+v.nudgeID); derr != nil {
				return 0, derr
			} else if ok {
				pending = append(pending, aevt)
				deposed = append(deposed, d)
			}
			// #2265 M1: terminal for the episode — the wedged session
			// drains (census-guarded at fire time; the failed write above
			// cleared the identity, the victim captured it under the row
			// lock).
			archives = append(archives, sessionArchive{
				taskID: v.id, taskShort: v.shortID, projectID: v.project,
				session: v.assignee, attempts: int(v.failures) + 1, reason: ArchiveReasonWedge,
			})
			applied++
			continue
		}
		// #1813 failed-state overlay: the lease lapse IS the attempt
		// failure — mark it, count it CONSECUTIVELY, and park the row
		// behind doubling backoff (auto-return-to-ready via the
		// existing cooldown candidacy gate; never a stage).
		// RETURNING failure_count: the event and the LeaseEvent report
		// the ROW's own post-write count — the gate's CASE decided under
		// this same row lock, so the audit channel can never outrun the
		// accounting (a gate-suppressed same-episode requeue reports the
		// real count, not a phantom +1 — the storm's audit-channel
		// shape). No row → raced a concurrent writer.
		var failuresAfter int32
		err := tx.QueryRow(ctx, `
			UPDATE tasks SET stage='backlog', stage_entered_at=now(),
				claim_token=NULL, claim_admission=NULL, admission_queued_at=NULL, lease_expires_at=NULL, assignee_session=NULL, implementer_session=NULL,
				claim_incremented_attempts=false, claim_persona=NULL,
				nudge_id=NULL, nudged_at=NULL, last_heartbeat_at=NULL,
				wait_on=NULL, wait_reason=NULL,
				last_attempt_failed=true,
				`+failureEpisodeCountSQL+`, last_failure_at=now(),
				`+failureEpisodeCooldownSQL("$2")+`
			WHERE id=$1 AND stage='in_progress' AND (lease_expires_at IS NULL OR lease_expires_at < now())
			RETURNING failure_count`,
			v.id, s.cfg.failureBackoff(int(v.failures)+1).Seconds()).Scan(&failuresAfter)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				continue // raced a concurrent writer: converged by them
			}
			return 0, err
		}
		if err := writeTransition(ctx, txQ{tx}, v.id, StageInProgress, StageBacklog, "", sys); err != nil {
			return 0, err
		}
		// #2100-R4's discipline extended to the reclaim's own
		// WHY (0073 lane 2): the audit trail names the reason
		// every other surface already carries (the S4 plane's
		// Reason, board_health's counters) — a dead-evidence
		// reclaim must never read as an unattributed lapse.
		reclaimWhy := p.reclaimReason[v.id]
		if reclaimWhy == "" {
			reclaimWhy = ReclaimReasonLapse // the unattributed wall-clock default (the S4 plane's own)
		}
		evt, err := recordEventTx(ctx, tx, v.project, "reconciler:reclaim:"+v.id+":"+v.episode,
			"reclaim", "task", v.id, sys,
			map[string]any{"task_id": v.id, "failure_count": failuresAfter,
				"reason":              reclaimWhy,
				"last_attempt_failed": true, "last_failure_at": time.Now().UTC()})
		if err != nil {
			return 0, err
		}
		pending = append(pending, evt)
		ev := leaseEvt(v, LeaseEventReclaimed)
		if ev.Reason = p.reclaimReason[v.id]; ev.Reason == "" {
			ev.Reason = ReclaimReasonLapse // the unattributed wall-clock default (every named path sets its own)
		}
		ev.FailureCount = failuresAfter
		leaseOut = append(leaseOut, ev)
		// #2265 M1 parity (the 2026-12-18 orphan leak): the wedge arm
		// drains its victim; the plain-lapse arm leaked its deposed
		// session — one ~90 MiB child per lapse cycle, the fleet grew
		// with cumulative failures under caps that bound only concurrent
		// claims. The candidate rides the same census-guarded fire
		// (below): a session holding a live claim elsewhere survives.
		archives = append(archives, sessionArchive{
			taskID: v.id, taskShort: v.shortID, projectID: v.project,
			session: v.assignee, attempts: int(v.failures) + 1, reason: ArchiveReasonDeposed,
		})
		applied++ // r1-C5: count what landed, not what was scanned
		// S8 (owner ruling 2026-10-30): the guarded UPDATE above proves
		// THIS sweep ended the claim (RowsAffected>0 under the expiry
		// predicate) — the deposed holder is aborted post-commit and the
		// deposal audit-logged in the same transaction as the reclaim.
		if d, aevt, ok, derr := s.deposeTx(ctx, tx, v.project, v.id, v.episode, v.assignee,
			"reconciler:reclaim:"+v.id+":"+v.episode); derr != nil {
			return 0, derr
		} else if ok {
			pending = append(pending, aevt)
			deposed = append(deposed, d)
		}
	}
	// S8 rollback guard (kill-test seam): the deposal audit rows and
	// delivery entries are collected but NOT yet durable — a fault here
	// rolls the whole reclaim back and the aborts must never fire on a
	// claim that never ended.
	if err := s.failAt(ctx, fpRC1PreCommit); err != nil {
		return 0, err
	}
	if err := s.commitPublishing(ctx, tx, pending...); err != nil {
		return 0, err
	}
	// #2129: the nudge pass runs strictly POST-COMMIT — a failed sweep
	// (the commit above, or any apply write) delivers no sentinel at
	// all, and the locks are already released so the pass's short
	// stamp transactions never queue behind this transaction's
	// delivery batch.
	nudgeApplied, nudgeEvents := s.deliverLadderNudges(ctx, p.outbound, sys)
	applied += nudgeApplied
	// POST-COMMIT projection (design 0072 S4): the decisions above are
	// durable; report them to the observation plane. The sink bounds
	// its own work (the app adapter's publish carries a timeout) — a
	// slow bus must never stall the next phase of the sweep.
	for _, ev := range append(append(freezeOut, leaseOut...), nudgeEvents...) {
		s.emitLease(ctx, ev)
	}
	// S8: the reclaims are COMMITTED — the deposed claims are superseded
	// for good. Cut each deposed session's in-flight generation now.
	// Post-commit ONLY (the delete path's r2 ordering rule): a pre-commit
	// abort could cut a session whose reclaim then rolls back — an abort
	// of a LIVE claim, the one guard this feature must never break.
	s.abortDeposedWorkers(ctx, deposed)
	// #2265 M1: the wedge verdicts' sessions drain next (same post-commit
	// posture; the aborts cut the in-flight turn, the archive releases
	// the child and the re-attachable marker).
	s.archiveSessions(ctx, archives)
	return applied, nil
}

// decideVictimV2 is the v2 decision arm for ONE victim — the post-0073
// lane-3 v2 graph: the #2044 no-advance budget's demotion, the R1
// response arm, the #2043 heartbeat-lapse suppression, the #2128
// fresh-due-mark veto, the busy BELT (the demoted busy arm under its
// coverage gate), and the quiet arms re-keyed to the heartbeat floor.
// Extracted from rc1Reclaims's decision loop (lane 2); lane 3's
// changes, owned and pinned: the busy arm re-shapes into the
// busy_belt deferral (the renewal that cleared the nudge slot is
// gone), the R3 re-nudge loop DIES with the in-process marks (an
// unmeasured silence falls to the wedge the heartbeat floor owns),
// and the movement/reaction rungs keep their seam arms while the
// PRODUCTION source (advisory-only since this lane) answers neither —
// the fake-source pins stay the regression suite for the seam
// contract, exactly the evolve ruling's pin-survival row. v3 victims
// never reach this arm (the coverage partition routes them to
// decideVictimV3).
func (s *Service) decideVictimV2(ctx context.Context, q Queryer, p *ladderPass, v victim, o AssigneeObservation, observed bool) {
	// The heartbeat-orbit budget at cap (#2044, the third #2040
	// orbit channel): K consecutive motionless heartbeat responses
	// (the handler's response arm only COUNTS them — re-declaring a
	// stamp credits nothing) exhaust presence-only renewal. The ONLY
	// motion reset is OBSERVER-side: a movement/busy/reaction renewal
	// in this very sweep zeroes the counter (the renew write's CASE
	// below), so a mover is bounded by evidence, never by a stamp.
	// At cap EVERY renewal arm is demoted for this lapse: the
	// worker's board_heartbeat is itself a tool call, so it emits
	// worker-activity PART frames (#2042's allowlist) that set
	// MovedSinceLastSweep and EventsAfterNudge alike — presence,
	// not reaction. hbAfterNudge skips (folded into its predicate
	// below) and the row proceeds to the ordinary quiet arms; a
	// live sentinel with no credited activity lands the wedge
	// verdict through the existing path. The belt on the demotion: a
	// row whose progress clock HAS crossed the mint never demotes —
	// unreachable through the write discipline (the heartbeat no
	// longer writes last_progress_at; only a claim/persona mint
	// does) it guards drifted or hand-edited states; a mover is
	// never wedged by the budget.
	noAdvAtCap, noAdvEvidence := noAdvanceAtCap(s.cfg.NoAdvanceHeartbeatCap, v.noAdvance, v.noEpochMotion)
	if noAdvAtCap {
		p.wedgeEvidence[v.id] = noAdvEvidence
	}
	// The heartbeat RESPONSE — OR'd in at EVERY rung (item 6
	// amendment): a board_heartbeat arriving after the sentinel is
	// the strong ALIVE signal, whatever the observation seam says.
	// Both timestamps are server-clock row writes — the comparison
	// is ordinal in one clock domain, never cross-process. At the
	// no-advance cap the arm is SKIPPED (the budget's decline: the
	// response already happened and was counted; the row falls
	// through as if the heartbeat had not answered).
	hbAfterNudge := !noAdvAtCap && v.nudgeID != "" && v.nudgedAt != nil && v.lastHeartbeat != nil &&
		v.lastHeartbeat.After(*v.nudgedAt)
	// The heartbeat-lapse arm (#2043, the 2026-11-15 incident's
	// remediation): the progress clock is the WORKER-anchored truth
	// (the claim mint is its only writer in an epoch — the renewal
	// write and, since the #2044 no-advance fix, the heartbeat
	// response both stay off it), so a progress stamp stale past
	// HeartbeatLapseThreshold (nil = lapsed by default) means NO
	// worker progress has been evidenced for the whole threshold
	// window — and observation evidence (movement frames, busy,
	// post-nudge reactions) CANNOT renew the row: frames without
	// progress were exactly the incident's renewal-forever orbit.
	// The evidence is zeroed HERE, before the renewal rungs consult
	// it, so the ladder falls through to its ordinary quiet arms
	// (nudge → heartbeat-or-wedge) with dead-evidence reclaim and the
	// no-evidence floor preserved. The response channel keeps its own
	// (counted, capped) budget above this override via hbAfterNudge:
	// presence renews below the cap, but it no longer refreshes
	// last_progress_at, so a presence-only epoch eventually lapses
	// this arm — the #2044 fix's honest direction.
	if v.progressLapsed && (o.MovedSinceLastSweep || o.EventsAfterNudge || o.Busy) {
		// The suppression is the arm's always-on signature
		// (board_ladder_heartbeat_lapse_total): would-be renewal
		// evidence denied by a stale progress clock — countable in
		// one scrape, the #2040 incident's counterfactual.
		ladderHeartbeatLapse.Inc()
		o.MovedSinceLastSweep = false
		o.EventsAfterNudge = false
		o.Busy = false
	}
	// The budget's own demotion (#2044): at cap the same three
	// observation facts read false for THIS lapse — they are the
	// heartbeat's own PART frames (presence), or evidence the
	// budget already discounted across K motionless responses. No
	// counter here: the cycles were counted at the response write
	// (board_heartbeat_noadvance_cycles_total); the wedge verdict
	// below carries the facts in its evidence prose + payload.
	if noAdvAtCap {
		o.MovedSinceLastSweep = false
		o.EventsAfterNudge = false
		o.Busy = false
	}
	// The #2128 fresh-due-mark veto: a row whose due-mark is
	// younger than the observation lag may NOT renew on the
	// observation legs (movement/busy) — the evidence inside that
	// window can be the parking turn's own trailing frames, which
	// the observation plane (~1s behind reality) still reads as
	// liveness. Same routing as the two arms above — the evidence
	// is zeroed HERE, before the renewal rung consults it, and the
	// row falls through to its ordinary quiet arms: a sentinel-less
	// due-marked row (the class ConsumeTurnEnd's nudge_id-IS-NULL
	// guard guarantees) lands on send(v) — the NUDGE the masking
	// renewal used to eat, delivered in THIS sweep, so a park whose
	// trailing frames land inside the window is still nudged well
	// inside one measure window (the born-red pin). The positional
	// legs are untouched: EventsAfterNudge is the ordinal answer
	// against a positioned sentinel (never lag-prone, and
	// structurally false for this class — no sentinel exists);
	// hbAfterNudge and dead-evidence reclaim are row-clock facts,
	// not observation. A nudge to a worker that immediately started
	// a new turn is the designed benign cost (queued, answered via
	// the response channel; a wrongful nudge is never a wrongful
	// wedge); the boundary is pinned — past the lag, observation
	// evidence renews exactly as before.
	if v.dueMarkFresh && (o.MovedSinceLastSweep || o.Busy) {
		ladderFreshDueMarkGuard.Inc()
		o.MovedSinceLastSweep = false
		o.Busy = false
	}
	// The busy BELT (0073 lane 3, §4 busy row + the F8 rollout note):
	// the busy arm demoted from the silent busy_gate renewal to the
	// R4-shaped deferral — a freeze-class write (source=busy_belt,
	// audited, the nudge slot SURVIVES so a queued sentinel is
	// answerable at the turn boundary through the response arm)
	// instead of a renewal that cleared the slot. The bound is
	// unchanged (boardBusyRenewCap: the belt write counts
	// busy_renews; a source latched busy-true-forever exhausts it in
	// 3 and the quiet arms proceed). The demotion's COVERAGE GATE
	// (#2151 review amendment 2): an authority-class presence row
	// publishing idle or dead VETOES the belt — the published truth
	// is the busy fact (#2132's stale-latched map renews nothing;
	// matrix row 3). Absent and non-authority rows keep the belt: no
	// published truth contradicts the map, and the belt is the
	// soak's temporary 2026-10-29 protection — REMOVED at the
	// post-soak owner review (lane 4's gate), never silently.
	// busyHonored: the belt's three bounds — the map says busy, the
	// cap is unexhausted, and no authority-class presence row
	// publishes idle/dead (the veto). The veto is also the alert's
	// trigger: o.Busy + a published idle/dead row is the #2132
	// disagreement (§2/§8.4's triangulation duty — diagnostics only;
	// the row already decided). The consult is GATED on o.Busy
	// (review round 1): a not-busy observation owes the presence
	// store nothing — the veto question exists only when the map
	// claims mid-turn.
	// #2420 class 2: the consult FAILURE typing — a degraded answer is
	// an ERROR, never evidence-absence (unknown ≠ error ≠ quiet; the
	// #2047 boundary asserted unchanged below). Count the fault
	// unconditionally (the liveness seam's own loud-gauge duty: "the
	// degraded state must be VISIBLE"), then route it.
	if o.Degraded {
		consultDegraded.Inc()
	}
	var rowVeto bool
	var vetoRow *PresenceRow
	if o.Busy {
		rowVeto, vetoRow = s.busyBeltRowVeto(ctx, q, v)
		if rowVeto {
			s.alertPresenceInconsistent(ctx, v, vetoRow)
		}
	}
	busyHonored := o.Busy && v.busyRenews < boardBusyRenewCap && !rowVeto
	switch {
	case hbAfterNudge:
		p.decisions[v.id] = ladderRenew // the worker answered the nudge on the response channel
		p.renewSource[v.id] = RenewSourceHeartbeat
		// The belt arm counts like the handler's response arm
		// (#2044): a renewal with no epoch motion is a budget
		// cycle; motion resets it.
		p.hbNoMotionRenew[v.id] = v.noEpochMotion
		return
	case o.Degraded && !v.progressLapsed && !v.dueMarkFresh:
		// The consult DEFER posture (#2420 class 2, the pre-fix
		// silent-drop's second seam): a faulted consult read as
		// no-evidence and routed healthy mid-turn workers to the
		// quiet arms (nudge → wedge on an unmeasurable silence).
		// The fault now routes to the R4 defer write instead: the
		// lease is held in place (the store plane is NOT the faulted
		// one — the write lands, audited, source=consult_degraded),
		// the nudge slot survives (a delivered sentinel is answered
		// at the turn boundary), no wedge on an unmeasurable consult,
		// no attempt burn — re-decided next sweep with evidence
		// re-consulted. BOUNDED by the worker-anchored arms (the
		// compose rule — the fault never overrides a landed row-side
		// truth): a worker silent past the #2043 lapse threshold and
		// a #2128-fresh park fall through to the quiet arms (they
		// still get their nudge), and the heartbeat-response arm
		// above already renewed a responder on row-side evidence
		// alone. The posture's own bound is the #2043 arm: a
		// degraded-deferred worker lapses the progress clock within
		// one threshold window and takes the quiet arms — the fault
		// can never hold a row beyond the worker-anchored truth.
		p.decisions[v.id] = ladderDefer
		p.renewSource[v.id] = RenewSourceConsultDegraded
		return
	case !observed:
		// RUNG 3 — no-evidence (Nil source, degraded adapter,
		// unindexed session): NEVER death, but not blindness
		// either when a nudge seam exists (item 6's
		// harness-agnostic wedge floor: deliver-a-message +
		// call-a-tool is the MINIMAL harness capability — the
		// heartbeat is the ONLY wedge detector at this rung).
		if s.nudger == nil {
			p.reclaimReason[v.id] = ReclaimReasonLapse
			return // no way to ask: the honest wall-clock path (pin 6)
		}
		if v.nudgeID == "" {
			p.send(v)
			return
		}
		p.decisions[v.id] = ladderWedge
		setWedgeEvidence(p.wedgeEvidence, v.id, "no response to the sentinel (no post-nudge heartbeat; no observation available)")
		return
	case busyHonored:
		// MID-TURN under the belt (the demoted 2026-10-29 busy-gate):
		// a session running a tool call is alive however silent it
		// looks — the R4 deferral shape holds it (renew-in-place,
		// source=busy_belt, audited, slot survives), the cap bounds
		// it, and the published idle/dead row vetoes it (above).
		p.decisions[v.id] = ladderDefer
		p.renewSource[v.id] = RenewSourceBusyBelt
		p.busyOnlyRenew[v.id] = true // the defer write counts busy_renews (the cap's input)
		return
	case o.MovedSinceLastSweep, o.EventsAfterNudge:
		// Alive by delta, by reaction to the sentinel — the seam's
		// renewal rungs. ADVISORY-ONLY in production since 0073
		// lane 3: the hub no longer answers either fact (its
		// cursors and marks are deleted; §2's demotion table), so
		// these arms fire only for sources that still answer them —
		// the interface's own contract, pinned by the fake-source
		// suite. The #2132 movement-renewal and the #2040 busy-renew
		// classes are structurally gone from the production graph.
		p.decisions[v.id] = ladderRenew
		switch {
		case o.MovedSinceLastSweep:
			p.renewSource[v.id] = RenewSourceMovement
		default:
			p.renewSource[v.id] = RenewSourceReaction
		}
		return
	// Opaque movement (management-frame deltas — settles, reseeds,
	// lease-state transitions, input materializations, unknown
	// types) carries ZERO renewal authority (#2042 round-1 fix): a
	// settle is never worker evidence, so it renews nothing and
	// arms nothing — the row falls straight through to the quiet
	// arms below. The reviewer's first-settle shape is the pin:
	// quiet + first settle + sweep → nudge, not renewal. (The
	// capped-authority intermediate was rejected: it preserved the
	// incident for ~3 lease windows per epoch and its counter
	// mutually re-armed with the busy cap — the exact orbit this
	// lane closes.) MovedOpaque remains on the seam for telemetry.
	case !o.Exists:
		p.decisions[v.id] = ladderReclaim // dead-evidence: the fast wall-clock path below
		p.reclaimReason[v.id] = ReclaimReasonDeadEvidence
		return
	case s.nudger == nil:
		// observed-quiet but no nudge seam: fall back (the nudge
		// ladder is inert without a sender)
		p.reclaimReason[v.id] = ReclaimReasonLapse
	case v.nudgeID == "":
		p.send(v)
	default:
		// The v2 wedge, re-keyed by 0073 lane 3: the sentinel is
		// positioned and NOTHING answered it — no post-nudge
		// heartbeat (hbAfterNudge above), no renewal evidence. The
		// in-process ordinal marks that used to split this arm into
		// the re-nudge loop and the measured wedge are DELETED (§3.4:
		// store-native ordinals are the v3 graph's answer; the R3
		// re-nudge loop is deleted, not suppressed) — the v2 silence
		// verdict is the HEARTBEAT FLOOR (item 6: deliver-a-message +
		// call-a-tool is the minimal harness capability; the nudge
		// contract's first move is board_heartbeat), the same shape
		// the no-evidence rung above always took. A fake-source
		// observation with EventsAfterNudge=true renews at the seam
		// arm above; here every measured or unmeasured silence
		// converges to the one verdict.
		p.decisions[v.id] = ladderWedge
		setWedgeEvidence(p.wedgeEvidence, v.id, "no post-nudge heartbeat response (the v2 silence verdict; the store-native ordinal is the v3 consult's)")
	}
}

// --- S8: the deposed-session abort (owner ruling 2026-10-30) ----------------------
//
// "When a lease is reclaimed, an abort should be sent to the session
// just to ensure it does stop." Lease expiry freed the row but never
// TOLD the old worker in any way it cannot ignore: an alive-but-slow
// session (the 2026-10-30 incident's exact shape — healthy workers
// mid-marathon turns, lapsed at exactly 45:00 while still generating)
// kept running after reclaim, two workers on one row until the old
// one's next board write surfaced the 409. The abort primitive already
// existed (abort_session semantics: cut the in-flight generation,
// history preserved) — it is now wired to every pass that definitively
// ends a claim.

// deposedWorker is one ended claim's old holder, captured at the
// reclaim that deposed it. The abort names the OLD session by its
// recorded identity — never a re-read of the row, which by delivery
// time may already name a fresh claimant (fresh sessions are
// spawner-minted per claim, ruling R9, so the captured id can never be
// the new holder).
type deposedWorker struct {
	taskID, session string
}

// deposeTx records the deposal in the SAME transaction as the reclaim
// it answers and returns the post-commit delivery entry. The audit row
// (action reclaim_abort) is S7's trail: WHICH session was deposed, WHEN
// (the event's created_at), and WHICH reclaim ended it (reclaimEventID
// — the deterministic id of the reclaim/wedge event committed beside
// it). The event id is deterministic (reconciler:reclaim-abort:<task>:
// <episode>, the episode keyed like the reclaim's own id) so a crashed
// sweep that replays writes no duplicate trail. ok=false — no event, no
// delivery — when there is no session identity to abort (the async
// spawn interim) or no abort seam installed (a nil seam dispatches
// nothing, and an audit row for nothing would lie: the pin is that the
// reclaim itself still succeeds, degraded honestly).
func (s *Service) deposeTx(ctx context.Context, tx pgx.Tx, project, taskID, episode, assignee, reclaimEventID string) (deposedWorker, Event, bool, error) {
	if assignee == "" || s.aborter == nil {
		return deposedWorker{}, Event{}, false, nil
	}
	evt, err := recordEventTx(ctx, tx, project, "reconciler:reclaim-abort:"+taskID+":"+episode,
		"reclaim_abort", "task", taskID, Actor{Kind: ActorSystem, Surface: SurfaceReconciler},
		map[string]any{"task_id": taskID, "session": assignee, "reclaim_event": reclaimEventID})
	if err != nil {
		return deposedWorker{}, Event{}, false, err
	}
	if evt.ID == "" {
		// Deterministic-id replay: a concurrent sweep already recorded
		// (and delivered) THIS deposal — a duplicate reclaim must not
		// re-abort an already-stopped session (idempotent no-op).
		return deposedWorker{}, Event{}, false, nil
	}
	return deposedWorker{taskID: taskID, session: assignee}, evt, true, nil
}

// deposeTaskTx is deposeTx's Task-shaped twin for the drift/settle
// paths (RC2 drift-done, closed-unmerged re-entry, the anchored-review
// settle): the episode derives from the row's own lease expiry (the
// claim-epoch key, RFC3339Nano; the claim token discriminates the
// degenerate lease-less claim), and the deposal is gated on a LIVE
// claim (claim_token non-empty) — an unclaimed row's recorded assignee
// is a corpse reference, not a deposable holder (the S8 guard: the
// abort fires only when a claim is actually superseded).
func (s *Service) deposeTaskTx(ctx context.Context, tx pgx.Tx, t *Task, reclaimEventID string) (deposedWorker, Event, bool, error) {
	if t.ClaimToken == "" {
		return deposedWorker{}, Event{}, false, nil
	}
	episode := t.ClaimToken
	if t.LeaseExpiresAt != nil {
		episode = t.LeaseExpiresAt.UTC().Format(time.RFC3339Nano)
	}
	return s.deposeTx(ctx, tx, t.ProjectID, t.ID, episode, t.AssigneeSession, reclaimEventID)
}

// abortDeposed delivers ONE deposed-session abort — post-commit,
// best-effort (the 409 claim_token arbitration remains the authority;
// this is the belt that makes the stop enforced rather than assumed).
// A zero entry (no session identity / no seam) delivers nothing.
func (s *Service) abortDeposed(ctx context.Context, d deposedWorker) {
	if s.aborter == nil || (d.taskID == "" && d.session == "") {
		return
	}
	if err := s.aborter(ctx, d.taskID, d.session); err != nil {
		slog.WarnContext(ctx, "board: deposed-worker abort delivery failed (the 409 arbitration remains)",
			"task_id", d.taskID, "session", d.session, "err", err.Error())
	}
}

// abortDeposedWorkers delivers a reclaim pass's abort batch — bounded
// concurrent (a mass-lapse incident reclaims N sessions in ONE sweep;
// sequential delivery would stall the sweep on the slowest pod), on the
// sweep's context, completing before the phase returns so callers and
// pins observe a settled batch.
func (s *Service) abortDeposedWorkers(ctx context.Context, deposed []deposedWorker) {
	if len(deposed) == 0 {
		return
	}
	var wg sync.WaitGroup
	sem := make(chan struct{}, boardNudgeDeliveryConcurrency)
	for _, d := range deposed {
		wg.Add(1)
		go func(d deposedWorker) { //nolint:gosec,contextcheck // G118/contextcheck: deliberate — bounded by the sem and the sweep ctx like the nudge batch; the abort must not be lost to a returning request ctx
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			s.abortDeposed(ctx, d)
		}(d)
	}
	wg.Wait()
}

// personaReclaimEvents + spawn nudges are the stage-persona claim
// lifecycle's sweep outputs (collected inside the RC1 transaction,
// published/spawned post-commit).
type personaReclaim struct {
	spawns  []nudge
	applied int
}

// rc1PersonaClaims converges stage-persona claims outside in_progress
// (in_review today — the only other stage a live claim exists in):
//
// (a) LAPSE pass — in_review rows holding an EXPIRED persona lease.
//
//	With the stage's persona still configured: #1813 accounting
//	(consecutive failure count + doubling backoff cooldown), the
//	dead claim cleared, a deterministic reclaim event. With the
//	persona config REMOVED mid-flight: the row converges to today's
//	unclaimed in_review shape (token+lease cleared, no accounting —
//	the mechanism left, not the worker).
//
// (b) RE-ARM pass — unclaimed in_review rows past their cooldown with
//
//	a persona configured: a fresh re-claim-class mint + post-commit
//	spawn of a FRESH persona worker (the dead-persona-worker
//	lease-lapse → fresh-reclaim path). A failure_count at the
//	attempts cap escalates to pending_input/escalated instead (the
//	human-only exit — a dead-persona loop never spins unbounded;
//	attempts themselves are never incremented by persona mints).
//
// Runs in its OWN transaction after rc1Reclaims (a fault at either
// failpoint aborts only its phase; the next sweep converges).
func (s *Service) rc1PersonaClaims(ctx context.Context) (personaReclaim, error) {
	var out personaReclaim
	sys := Actor{Kind: ActorSystem, Surface: SurfaceReconciler}

	// --- (a) lapse pass ---------------------------------------------------
	// The suspension freeze applies to persona claims exactly as to
	// worker claims (suspend.go): a reviewer whose workspace is
	// suspended is renewed in place — no #1813 accounting, no attempt
	// burn — and the re-arm pass below skips the workspace (a fresh
	// reviewer spawn would auto-RESUME the workspace through the
	// activator).
	frozen := s.suspendSnapshot(ctx)
	// 2026-12-27: the backpressure hold applies to reviewer claims too
	// (the reviewer is a worker on the same starved pod).
	pressureHeld := s.pressureHoldSnapshot(time.Now())
	rows, err := s.q().Query(ctx, `
		SELECT t.id, t.project_id, COALESCE(t.lease_expires_at::text, 'null'), t.failure_count,
			COALESCE(t.short_id,''), COALESCE(t.assignee_session,''), COALESCE(p.target_workspace_id::text,''), t.kind
		FROM tasks t
		LEFT JOIN projects p ON p.id = t.project_id
		WHERE t.stage='in_review' AND t.lease_expires_at IS NOT NULL AND t.lease_expires_at < now()`)
	if err != nil {
		return out, err
	}
	type lapseVictim struct {
		id, project, episode string
		failures             int32
		shortID, assignee    string
		ws                   string
		kind                 string
	}
	var lapses []lapseVictim
	for rows.Next() {
		var v lapseVictim
		if err := rows.Scan(&v.id, &v.project, &v.episode, &v.failures, &v.shortID, &v.assignee, &v.ws, &v.kind); err != nil {
			rows.Close()
			return out, err
		}
		lapses = append(lapses, v)
	}
	rows.Close()

	for _, v := range lapses {
		_, held := pressureHeld[v.ws]
		if frozen[v.ws] || held {
			// FREEZE: the reviewer's workspace is suspended — renew the
			// persona lease in place, keep the claim, no accounting. The
			// ordinary lapse/ladder runs when the workspace resumes.
			tx, err := s.store.pool.Begin(ctx)
			if err != nil {
				return out, err
			}
			// The stage guard is the phantom-event belt (the sibling
			// arms' discipline): the lapse SELECT ran UNLOCKED, so a
			// concurrent stage move between scan and write yields 0
			// rows — converged by them, no renewal, no event.
			tag, err := tx.Exec(ctx, freezeLeaseSQL, v.id, s.cfg.LeaseDuration.Seconds(), StageInReview)
			if err != nil {
				_ = tx.Rollback(ctx)
				return out, err
			}
			if tag.RowsAffected() == 0 {
				_ = tx.Rollback(ctx)
				continue // raced a concurrent writer: converged by them
			}
			var pending []Event
			if !frozen[v.ws] {
				// The backpressure hold's audit row — the implementer
				// arm's (applyPressureHold) one-row-per-lapse discipline,
				// so a held reviewer is as visible as a held worker.
				evt, err := recordEventTx(ctx, tx, v.project,
					"reconciler:pressurehold:"+v.id+":"+v.episode,
					ActionPressureHold, "task", v.id, Actor{Kind: ActorSystem, Surface: SurfaceReconciler},
					map[string]any{
						"task_id":      v.id,
						"stage":        StageInReview,
						"source":       RenewSourceBackpressure,
						"workspace_id": v.ws,
						"since":        pressureHeld[v.ws].UTC().Format(time.RFC3339),
					})
				if err != nil {
					_ = tx.Rollback(ctx)
					return out, err
				}
				if evt.ID != "" {
					pending = append(pending, evt)
				}
			}
			if err := s.commitPublishing(ctx, tx, pending...); err != nil {
				return out, err
			}
			source := RenewSourceSuspended
			if !frozen[v.ws] {
				source = RenewSourceBackpressure
				leaseRenewalsBySource.WithLabelValues(RenewSourceBackpressure).Inc()
			}
			s.emitLease(ctx, LeaseEvent{
				Kind: LeaseEventRenewed, TaskID: v.id, TaskShortID: v.shortID, ProjectID: v.project,
				Assignee: v.assignee, Source: source, FailureCount: v.failures,
			})
			out.applied++
			continue
		}
		var persona *PersonaConfig
		if p := s.projectFor(ctx, v.project); p != nil {
			// §7: a wrap-up row's claim resolves the WRAP-UP reviewer
			// persona (never the in_review stage persona — the wrap-up
			// claim is engine-minted, independent of stagePersonas).
			if v.kind == TaskKindWrapup {
				persona = s.wrapUpReviewerForProject(ctx, p)
			} else {
				persona = s.stagePersona(ctx, p, StageInReview)
			}
		}
		tx, err := s.store.pool.Begin(ctx)
		if err != nil {
			return out, err
		}
		if persona == nil {
			// Config removed mid-flight: converge to today's unclaimed
			// in_review shape (no accounting, no transition).
			tag, err := tx.Exec(ctx, `
				UPDATE tasks SET claim_token=NULL, claim_admission=NULL, admission_queued_at=NULL, lease_expires_at=NULL, claim_persona=NULL,
					nudge_id=NULL, nudged_at=NULL, last_heartbeat_at=NULL, wait_on=NULL, wait_reason=NULL
				WHERE id=$1 AND stage='in_review' AND lease_expires_at < now()`, v.id)
			if err != nil {
				_ = tx.Rollback(ctx)
				return out, err
			}
			if tag.RowsAffected() == 0 {
				_ = tx.Rollback(ctx)
				continue // raced a concurrent writer: converged by them
			}
			evt, err := recordEventTx(ctx, tx, v.project, "reconciler:reclaim:"+v.id+":"+v.episode,
				"reclaim", "task", v.id, sys,
				map[string]any{"task_id": v.id, "stage": StageInReview, "persona_cleared": true})
			if err != nil {
				_ = tx.Rollback(ctx)
				return out, err
			}
			pending := []Event{evt}
			// S8: the config-removal lapse ends the reviewer's claim too
			// — the deposed persona session is aborted post-commit.
			d, aevt, ok, derr := s.deposeTx(ctx, tx, v.project, v.id, v.episode, v.assignee,
				"reconciler:reclaim:"+v.id+":"+v.episode)
			if derr != nil {
				_ = tx.Rollback(ctx)
				return out, derr
			}
			if ok {
				pending = append(pending, aevt)
			}
			if err := s.commitPublishing(ctx, tx, pending...); err != nil {
				return out, err
			}
			// S4: the config-cleared convergence is a reclaim the
			// observation plane reports too (which claim went away and
			// why — the 2026-10-30 incident's invisible-lapse class).
			s.emitLease(ctx, LeaseEvent{
				Kind: LeaseEventReclaimed, TaskID: v.id, TaskShortID: v.shortID, ProjectID: v.project,
				Assignee: v.assignee, Reason: ReclaimReasonPersonaCleared, FailureCount: v.failures,
			})
			if ok {
				s.abortDeposed(ctx, d)
			}
			out.applied++
			continue
		}
		// #1813: the persona lease lapse IS the attempt failure — mark
		// it, count it CONSECUTIVELY, park behind doubling backoff
		// (the re-arm pass below honors the cooldown; auto-return, never
		// a stage change — the review work is done, only the reviewer
		// died). #1947 (rc1 parity): the lapse also clears the DEAD
		// claim's recorded identity — rc1's in_progress reclaim clears
		// assignee_session on lapse, and the persona pass is its
		// in_review twin. A corpse assignee left on the row poisons the
		// #1832 WS4 stillborn guard for the NEXT claimant: between the
		// re-arm's mint and the fresh reviewer's spawn-stamp, a
		// heartbeat carrying the FRESH token consults the row's assignee
		// — the dead prior worker — and its zero-turn evidence refuses
		// the renewal (the live 03:49Z finding: every re-armed claimant
		// unrenewable, churning forever). #1959: this clear is now
		// bounce-SAFE by construction — the bounce's identity input is
		// implementer_session (captured at the forward exit), which this
		// pass deliberately does NOT touch: the reviewer's death cannot
		// strand the row un-bounceable the way it emptied
		// assignee_session (the #1959 live refusals were verdicts landing
		// in exactly that emptied window).
		// RETURNING failure_count: the event and the LeaseEvent report
		// the ROW's own post-write count — the gate's CASE decided under
		// this same row lock (the audit channel never outruns the
		// accounting; a gate-suppressed same-episode requeue reports the
		// real count, not a phantom +1). No row → raced a concurrent
		// writer: converged by them.
		// tsk-salted-hurdle-covers: an ANSWERED reviewer (a recorded-
		// but-refused verdict under this claim) lapses WITHOUT a strike
		// (verdict_refusal.go) — decided under the row lock.
		answered, aerr := verdictAnsweredTx(ctx, tx, v.id)
		if aerr != nil {
			_ = tx.Rollback(ctx)
			return out, aerr
		}
		var failuresAfter int32
		err = tx.QueryRow(ctx, `
			UPDATE tasks SET claim_token=NULL, claim_admission=NULL, admission_queued_at=NULL, lease_expires_at=NULL, assignee_session=NULL, claim_persona=NULL,
				nudge_id=NULL, nudged_at=NULL, last_heartbeat_at=NULL, wait_on=NULL, wait_reason=NULL,
				`+answeredLastAttemptFailedSQL("$3")+`,
				`+answeredFailureEpisodeCountSQL("$3")+`, `+answeredLastFailureAtSQL("$3")+`,
				`+failureEpisodeCooldownSQL("$2")+`
			WHERE id=$1 AND stage='in_review' AND lease_expires_at < now()
			RETURNING failure_count`,
			v.id, s.cfg.failureBackoff(int(v.failures)+1).Seconds(), answered).Scan(&failuresAfter)
		if err != nil {
			_ = tx.Rollback(ctx)
			if errors.Is(err, pgx.ErrNoRows) {
				continue
			}
			return out, err
		}
		evt, err := recordEventTx(ctx, tx, v.project, "reconciler:reclaim:"+v.id+":"+v.episode,
			"reclaim", "task", v.id, sys,
			map[string]any{"task_id": v.id, "stage": StageInReview, "persona": persona.Label(),
				"reason": reclaimReasonFor(answered, ReclaimReasonPersonaLapse), "verdict_answered": answered,
				"failure_count": failuresAfter, "last_attempt_failed": !answered, "last_failure_at": time.Now().UTC()})
		if err != nil {
			_ = tx.Rollback(ctx)
			return out, err
		}
		pending := []Event{evt}
		// S8: the persona lapse is the in_review twin of RC1's reclaim —
		// the deposed reviewer session is aborted post-commit, its
		// deposal audit-logged beside the lapse.
		d, aevt, ok, derr := s.deposeTx(ctx, tx, v.project, v.id, v.episode, v.assignee,
			"reconciler:reclaim:"+v.id+":"+v.episode)
		if derr != nil {
			_ = tx.Rollback(ctx)
			return out, derr
		}
		if ok {
			pending = append(pending, aevt)
		}
		if err := s.commitPublishing(ctx, tx, pending...); err != nil {
			return out, err
		}
		// S4: the persona lease lapse is a reclaim on the observation
		// plane — the reviewer's death re-queues the row (the re-arm
		// pass below owns the fresh claim), and the 2026-10-30
		// incident's finding was that this transition left no event.
		s.emitLease(ctx, LeaseEvent{
			Kind: LeaseEventReclaimed, TaskID: v.id, TaskShortID: v.shortID, ProjectID: v.project,
			Assignee: v.assignee, Reason: reclaimReasonFor(answered, ReclaimReasonPersonaLapse), FailureCount: failuresAfter,
		})
		if answered {
			verdictAnsweredReleases.Inc()
		}
		if ok {
			s.abortDeposed(ctx, d)
		}
		out.applied++
	}

	// --- (b) re-arm pass --------------------------------------------------
	// personaRearmCandidatesSQL (persona.go — the ownership-adjacent
	// seam) selects unclaimed, cooldown-expired, NOT-paused rows with
	// NO config prefilter: under the flipped floor the persona fires
	// with zero stored rows, so any EXISTS gate would exclude the
	// shipped default posture (round-2 review, blocking). Go's
	// stagePersona resolution is the sole authority; a candidate with
	// no resolved persona is skipped without a write. A paused
	// escalated row waits for resume to converge (pause gates claims;
	// pending_input entry while paused is legal either way).
	rows, err = s.q().Query(ctx, personaRearmCandidatesSQL)
	if err != nil {
		return out, err
	}
	type rearmCandidate struct {
		id, project string
		failures    int32
		ws          string
		kind        string
	}
	var candidates []rearmCandidate
	for rows.Next() {
		var v rearmCandidate
		if err := rows.Scan(&v.id, &v.project, &v.failures, &v.ws, &v.kind); err != nil {
			rows.Close()
			return out, err
		}
		candidates = append(candidates, v)
	}
	rows.Close()

	for _, v := range candidates {
		// Suspension freeze (suspend.go): a suspended workspace's rows
		// wait for resume — no re-arm mint (the fresh reviewer's spawn
		// would auto-RESUME the workspace through the activator), and
		// no escalation write either (the whole pass is inert for the
		// workspace; on resume the ordinary machinery converges).
		if frozen[v.ws] {
			continue
		}
		p := s.projectFor(ctx, v.project)
		if p == nil {
			continue
		}
		// §7: per-row persona resolution — a wrap-up row re-claims under
		// the WRAP-UP reviewer persona (the frozen charter description
		// rides the row; a lapsed/dead reviewer converges HERE with a
		// fresh claim + spawn of the SAME window). Escalation at the
		// attempts cap applies unchanged (failed/escalated — rearm's
		// wrap-up branch returns the row to in_review).
		persona := s.stagePersona(ctx, p, StageInReview)
		if v.kind == TaskKindWrapup {
			persona = s.wrapUpReviewerForProject(ctx, p)
		}
		if persona == nil {
			continue
		}
		tx, err := s.store.pool.Begin(ctx)
		if err != nil {
			return out, err
		}
		// Claim-time escalation (the AttemptsCap discipline): a persona
		// row whose consecutive failures reached the cap escalates to
		// FAILED (000050: exhaustion is a failure, never an input
		// costume) — rearm arbitrates the loop.
		if int(v.failures) >= s.cfg.AttemptsCap {
			tag, err := tx.Exec(ctx, `
				UPDATE tasks SET stage='failed', stage_entered_at=now(), pending_origin='escalated', pending_input=false,
					wait_on=NULL, wait_reason=NULL, cooldown_until=NULL
				WHERE id=$1 AND stage='in_review' AND claim_token IS NULL`, v.id)
			if err != nil {
				_ = tx.Rollback(ctx)
				return out, err
			}
			if tag.RowsAffected() == 0 {
				_ = tx.Rollback(ctx)
				continue
			}
			if err := writeTransition(ctx, txQ{tx}, v.id, StageInReview, StageFailed, "", sys); err != nil {
				_ = tx.Rollback(ctx)
				return out, err
			}
			// Episode-unique id (nanos): failure_count resets on the
			// human re-arm (rearm.go) — an id keyed on the count would
			// collide across escalation episodes and silently drop the
			// audit event (ON CONFLICT DO NOTHING).
			evt, err := recordEventTx(ctx, tx, v.project, "reconciler:escalate:"+v.id+":"+strconv.FormatInt(time.Now().UnixNano(), 10),
				"escalate", "task", v.id, sys,
				map[string]any{"task_id": v.id, "stage": StageInReview, "persona": persona.Label(),
					"failure_count": v.failures, "exhausted": true})
			if err != nil {
				_ = tx.Rollback(ctx)
				return out, err
			}
			if err := s.commitPublishing(ctx, tx, evt); err != nil {
				return out, err
			}
			out.applied++
			continue
		}
		// #2265 M3 (§5.1 — rearm's in_review re-mint is a mint site): a
		// memory-starved pod defers the reviewer re-claim — the row sits
		// in_review unclaimed (the §7 carve-out's own convergence path:
		// THIS pass re-mints when admission clears, on the sweep
		// cadence). Quiet deferral, LOUD log — never silent.
		if deferred, reason := s.admissionDeferred(ctx, v.ws); deferred {
			s.logAdmissionDeferral(ctx, v.ws, v.project, v.id, reason)
			_ = tx.Rollback(ctx)
			continue
		}
		token := uuidNew()
		tag, err := tx.Exec(ctx, `
			UPDATE tasks SET `+personaClaimSQL+`
			WHERE id=$1 AND stage='in_review' AND claim_token IS NULL AND NOT paused AND continuation_pending_at IS NULL
			  AND (cooldown_until IS NULL OR cooldown_until < now())`,
			v.id, token, s.cfg.LeaseDuration.Seconds(), persona.Label())
		if err != nil {
			_ = tx.Rollback(ctx)
			return out, err
		}
		if tag.RowsAffected() == 0 {
			_ = tx.Rollback(ctx)
			continue // raced (cooldown/re-arm elsewhere): converged
		}
		evt, err := personaClaimEventTx(ctx, tx, v.project, v.id, StageInReview, persona, "reconciler", int(v.failures))
		if err != nil {
			_ = tx.Rollback(ctx)
			return out, err
		}
		if err := s.commitPublishing(ctx, tx, evt); err != nil {
			return out, err
		}
		// Post-commit spawn (r1-C5): the fresh persona worker's charter
		// carries the minted token; spawnFor re-resolves the persona.
		out.spawns = append(out.spawns, nudge{taskID: v.id, token: token, spawn: true})
	}
	return out, nil
}

// dispatchDrive feeds claimable work to fresh workers via the engine
// (§4.4 "event-driven with a sweep backstop"): for every workspace whose
// projects hold claimable candidates and free slots, claim until the
// arbiter says done. Bounded per sweep; the engine's own DRR/slots logic
// terminates each workspace's loop.
func (s *Service) dispatchDrive(ctx context.Context) (int, error) {
	if s.spawner == nil {
		return 0, nil // no spawn seam installed: the drive is inert (no lease churn)
	}
	if s.flatAdmission(ctx) {
		// design 0082 §4.4.5: the backstop iterates OWNERS (admitctl.go).
		return s.dispatchDriveFlat(ctx)
	}
	// #2265 M2 (§4.1): the WORKSPACE fleet count ($1) is the drive's
	// workspace candidacy — now in the SLOT GATE's occupancy arithmetic
	// (slots.go: parked rows and lapsed leases release fleet capacity
	// too, so a fleet of parked waits still drives). The per-project
	// worker_slots gate binds at claimOnce (the 2026-12-13 ruling — the
	// drive's claim attempts are serialized through it); an at-slots
	// project no-gants cleanly at ClaimNext, so no per-project filter is
	// needed here. A memory-deferred workspace is NOT filtered here: the
	// consult at claimOnce decides and LOGS (a filtered workspace would
	// defer silently — the guard's hard rule).
	rows, err := s.q().Query(ctx, `
		SELECT DISTINCT p.target_workspace_id::text FROM projects p
		WHERE p.status='active' AND p.target_workspace_id IS NOT NULL
		  AND (p.slot_cooldown_until IS NULL OR p.slot_cooldown_until < now())
		  AND (SELECT count(*) FROM tasks tw
		       JOIN projects pw ON pw.id = tw.project_id
		       WHERE pw.target_workspace_id = p.target_workspace_id
		         AND `+fleetOccupancyWhere+`) < $1
	  AND EXISTS (SELECT 1 FROM tasks t3 JOIN epics e3 ON e3.id=t3.epic_id
	              WHERE t3.project_id=p.id AND e3.status='active'
	                AND t3.kind='story'
	                AND t3.stage='backlog'
	                AND NOT t3.is_blocked
	                AND NOT t3.paused
	                AND NOT t3.pending_input
	                AND (t3.cooldown_until IS NULL OR t3.cooldown_until < now()))`,
		s.cfg.workerCapOrDefault())
	if err != nil {
		return 0, err
	}
	var workspaces []string
	for rows.Next() {
		var ws string
		if err := rows.Scan(&ws); err != nil {
			rows.Close()
			return 0, err
		}
		workspaces = append(workspaces, ws)
	}
	rows.Close()

	// Suspension freeze (suspend.go): a suspended workspace is not
	// driven — the claim choke point would refuse anyway (quiet
	// no-grant), and skipping here avoids the per-sweep transaction
	// churn. The workspace re-enters the drive the scan after resume.
	if frozen := s.suspendSnapshot(ctx); len(frozen) > 0 && len(workspaces) > 0 {
		driven := workspaces[:0]
		for _, ws := range workspaces {
			if !frozen[ws] {
				driven = append(driven, ws)
			}
		}
		workspaces = driven
	}

	const maxClaimsPerSweep = 64
	granted := 0
	for _, ws := range workspaces {
		for granted < maxClaimsPerSweep {
			c, err := s.ClaimNext(ctx, "dispatch:"+ws, ws)
			if err != nil {
				if err == ErrNoCandidate {
					break
				}
				return granted, err
			}
			if c.Escalated {
				continue // the escalated row waits for a human; claim the next
			}
			granted++
		}
	}
	return granted, nil
}

// pendingCoupling: worker-origin pending-input auto-stage (token-keeping)
// and resolution resume (lease re-armed, NO mint — the r11 preserve-case).
// #2127: the coupling is production-wired (the app-layer PendingInputSource
// reads the harness's live ask registry); the source consult is
// workspace-scoped (the project's target — the pod holding the session),
// and the staged wait_reason names the ask class so board_health's
// waiting section says WHAT the worker is blocked on.
//
// Design 0073 §3.3 F2 (lane 1): the AskEpisodeCap arm rides BOTH writes.
// The ask-resolution cycle count comes from the presence feed (the
// agentd fold counts per session; one board worker per claim, R9 —
// per-session IS per-claim-epoch; nil seam / no row = the arm is inert
// and today's coupling behavior stands verbatim). At the cap the
// coupling escalates pending_input origin ask_loop (the owner question)
// INSTEAD of re-arming — the repeated-ask orbit (#2127's live shape:
// ask → stage → deny → resume(+lease) → ask…) terminates at the owner
// in at most cap cycles, never an unbounded loop. The stage arm carries
// the race close: when the resume write misses the escalation by one
// publication tick (the count landed after the sweep's consult), the
// NEXT ask's open escalates there — within the cap either way.
func (s *Service) pendingCoupling(ctx context.Context) (staged, resumed, askLoop int, err error) {
	if s.pending == nil {
		return 0, 0, 0, nil
	}
	sys := Actor{Kind: ActorSystem, Surface: SurfaceReconciler}

	// Auto-stage: in_progress rows whose worker session holds an
	// unanswered question/permission. Token + identity + provenance flag
	// are all untouched (the other token-keeping write).
	rows, err := s.q().Query(ctx, `
		SELECT t.id, t.project_id, p.target_workspace_id::text, t.assignee_session FROM tasks t
		JOIN projects p ON p.id = t.project_id
		WHERE t.stage='in_progress' AND t.assignee_session IS NOT NULL`)
	if err != nil {
		return 0, 0, 0, err
	}
	type rowT struct {
		id, project, workspace, assignee string
	}
	var live []rowT
	for rows.Next() {
		var r rowT
		if err := rows.Scan(&r.id, &r.project, &r.workspace, &r.assignee); err != nil {
			rows.Close()
			return 0, 0, 0, err
		}
		live = append(live, r)
	}
	rows.Close()
	for _, r := range live {
		st, err := s.pending.PendingInput(ctx, r.workspace, r.assignee)
		if err != nil || !st.HasPendingInput {
			continue
		}
		// The F2 stage arm (the publication-lag race close): the budget
		// is exhausted and visible — this ask's open escalates instead
		// of staging another worker-wait cycle.
		if exhausted, episodes := s.askEpisodeBudgetExhausted(ctx, r.workspace, r.assignee); exhausted {
			// Eligibility mirrors the stage write's own (never an
			// event-wait, never an already-ask_loop row, never a
			// DECLARED reason — the prefix predicate the refresh leg
			// shares), so the escalation cannot clobber anything the
			// ordinary stage would not.
			did, err := s.escalateAskLoop(ctx, r.id, r.project, sys, episodes, `
				id=$2 AND stage='in_progress' AND wait_on IS DISTINCT FROM 'event'
				  AND pending_origin IS DISTINCT FROM 'ask_loop'
				  AND (NOT pending_input
				       OR (pending_origin='worker' AND wait_reason LIKE $3))`,
				r.id, pendingWaitReasonPrefix+"%")
			if err != nil {
				return staged, resumed, askLoop, err
			}
			if did {
				askLoop++
			}
			continue
		}
		reason := composePendingWaitReason(st)
		tx, err := s.store.pool.Begin(ctx)
		if err != nil {
			return staged, resumed, askLoop, err
		}
		// r1 (round-0 finding 4): the reason REFRESHES on a class
		// transition — a permission ask answered while a question ask
		// rises must not leave board_health naming the wrong class until
		// full resolution. The refresh leg is worker-origin-only (another
		// origin's park — escalated, drift_review — owns its own dress)
		// AND coupling-marked-only: wait_reason LIKE the composer's own
		// prefix (pendingWaitReasonPrefix) — a DECLARED reason
		// (board_wait's worker-authored prose) never matches and is never
		// clobbered.
		//
		// r2 (round-1's blocker — event-wait-restage-clobber): the
		// predicate also carries a wait_on GUARD. An EVENT-WAIT row is
		// pending_input=false by design (declareEvent clears the flag,
		// wait.go) — the first disjunct `NOT pending_input` matched it,
		// so a sweep that saw a live ask on the assignee's session would
		// flip the row to a user-wait and REPLACE the declared reason,
		// silently destroying the declared event-wait (the coupling now
		// being live made this reachable production behavior). NULL and
		// 'user' rows are unaffected (NULL IS DISTINCT FROM 'event').
		// The audit event stays id-keyed/idempotent — a refresh re-runs
		// the no-op conflict, the ROW write is the observable.
		tag, err := tx.Exec(ctx, `
			UPDATE tasks SET pending_input=true, pending_origin='worker', wait_on='user', wait_reason=$2, updated_at=now()
			WHERE id=$1 AND stage='in_progress' AND wait_on IS DISTINCT FROM 'event'
			  AND (NOT pending_input
			       OR (pending_origin='worker' AND wait_reason IS DISTINCT FROM $2 AND wait_reason LIKE $3))`,
			r.id, reason, pendingWaitReasonPrefix+"%")
		if err != nil {
			_ = tx.Rollback(ctx)
			return staged, resumed, askLoop, err
		}
		if tag.RowsAffected() > 0 {
			evt, err := recordEventTx(ctx, tx, r.project, "reconciler:pending:"+r.id, "pending_stage",
				"task", r.id, sys, map[string]any{
					"task_id":             r.id,
					"wait_reason":         reason,
					"pending_permissions": st.PendingPermissions,
					"pending_questions":   st.PendingQuestions,
				})
			if err != nil {
				_ = tx.Rollback(ctx)
				return staged, resumed, askLoop, err
			}
			staged++
			if err := s.commitPublishing(ctx, tx, evt); err != nil {
				return staged, resumed, askLoop, err
			}
		} else {
			if err := tx.Commit(ctx); err != nil {
				return staged, resumed, askLoop, err
			}
		}
	}

	// Resume: flagged rows (worker origin) whose session's question
	// resolved — flag cleared, the lease re-armed in place (000050: the
	// stage never moved); the held token is unchanged, so the
	// provenance flag is untouched.
	rows, err = s.q().Query(ctx, `
		SELECT t.id, t.project_id, p.target_workspace_id::text, t.assignee_session FROM tasks t
		JOIN projects p ON p.id = t.project_id
		WHERE t.pending_input AND t.pending_origin='worker' AND t.assignee_session IS NOT NULL`)
	if err != nil {
		return staged, resumed, askLoop, err
	}
	var pend []rowT
	for rows.Next() {
		var r rowT
		if err := rows.Scan(&r.id, &r.project, &r.workspace, &r.assignee); err != nil {
			rows.Close()
			return staged, resumed, askLoop, err
		}
		pend = append(pend, r)
	}
	rows.Close()
	for _, r := range pend {
		st, err := s.pending.PendingInput(ctx, r.workspace, r.assignee)
		if err != nil || st.HasPendingInput {
			continue
		}
		// The F2 resume arm — the design's exact placement: the ask
		// RESOLVED, and the budget this claim burned on ask-resolution
		// cycles is exhausted. Re-arming here would buy the next ask
		// its full orbit leg (the unbounded #2127 shape); the coupling
		// parks the row as the owner question instead — origin
		// ask_loop, the flag stays set, the claim token, stage, lease
		// and identity are all untouched (an owner question, never a
		// kill, never a re-pool; flagged rows are never sweep victims).
		// #2203: the prefix predicate — the escalation, like the
		// resume below it, is the coupling's to write only over its
		// OWN parks; a DECLARED wait is an owner question already.
		if exhausted, episodes := s.askEpisodeBudgetExhausted(ctx, r.workspace, r.assignee); exhausted {
			did, err := s.escalateAskLoop(ctx, r.id, r.project, sys, episodes, `
				id=$2 AND pending_input AND pending_origin='worker' AND wait_reason LIKE $3`,
				r.id, pendingWaitReasonPrefix+"%")
			if err != nil {
				return staged, resumed, askLoop, err
			}
			if did {
				askLoop++
			}
			continue
		}
		// The model pre-step (design 0077 §5.2): the story's resolved
		// model applies to the SAME held session BEFORE the lease
		// re-arm (the R4 claim amendment's resume arm). A failure skips
		// the resume — the row stays parked and the ladder re-drives
		// (never a mismatched-session re-arm; the story's model is the
		// contract). nil seam / nil ref = no-op (the inert-engine
		// shape; no model level; the §6 stale fallback — the held
		// session keeps its model).
		if s.modelSwitcher != nil {
			if err := s.modelSwitcher(ctx, r.workspace, r.assignee, r.id); err != nil {
				slog.WarnContext(ctx, "board: pending-input resume model switch failed — the resume skips (the ladder re-drives)",
					"task_id", r.id, "assignee", r.assignee, "err", err.Error())
				continue
			}
		}
		tx, err := s.store.pool.Begin(ctx)
		if err != nil {
			return staged, resumed, askLoop, err
		}
		// #2203 (the soak's F1, the hard-gate failure): the resume
		// half may clear ONLY the parks the coupling itself staged —
		// a wait_reason carrying the composer's prefix, the same key
		// the stage arm's refresh leg guards with. A DECLARED wait
		// (board_wait's worker-authored prose) and the alias's
		// reason-less flag are NEVER the coupling's to clear: the ask
		// registry's quiet (a declared wait holds no ask) is not the
		// human's answer — their exits are the advance-or-declare
		// contract's (the manager surface). Pre-fix this write
		// destroyed the declared wait on the first sweep after it
		// landed and the row fell to the ladder's ordinary wedge path
		// (the soak's single M2 false wedge, 45m = this arm's own
		// lease re-arm).
		tag, err := tx.Exec(ctx, `
			UPDATE tasks SET pending_input=false, pending_origin=NULL,
				wait_on=NULL, wait_reason=NULL,
				claim_admission='continuation', admission_queued_at=NULL,
				lease_expires_at=now()+make_interval(secs=>$2::float8), updated_at=now()
			WHERE id=$1 AND pending_input AND pending_origin='worker' AND wait_reason LIKE $3`,
			r.id, s.cfg.LeaseDuration.Seconds(), pendingWaitReasonPrefix+"%")
		if err != nil {
			_ = tx.Rollback(ctx)
			return staged, resumed, askLoop, err
		}
		if tag.RowsAffected() > 0 && s.flatAdmission(ctx) {
			// design 0082 §4.2: M7 is an accounted continuation — never
			// refused (the harness turn proceeds whatever the board
			// decides); a landing above a level's bound is counted.
			if err := s.recordCouplingResumeTx(ctx, tx, r.project); err != nil {
				_ = tx.Rollback(ctx)
				return staged, resumed, askLoop, err
			}
		}
		if tag.RowsAffected() > 0 {
			evt, err := recordEventTx(ctx, tx, r.project, "reconciler:resume:"+r.id, "resume",
				"task", r.id, sys, map[string]any{"task_id": r.id})
			if err != nil {
				_ = tx.Rollback(ctx)
				return staged, resumed, askLoop, err
			}
			resumed++
			if err := s.commitPublishing(ctx, tx, evt); err != nil {
				return staged, resumed, askLoop, err
			}
		} else {
			if err := tx.Commit(ctx); err != nil {
				return staged, resumed, askLoop, err
			}
		}
	}
	return staged, resumed, askLoop, nil
}

// askEpisodeBudgetExhausted is the F2 arm's consult: the presence feed's
// ask-resolution cycle count for one assignee against AskEpisodeCap.
// The safe default is NOT-exhausted on every degradation — nil seam
// (the publisher flag off), no row (never published), consult error
// (transient): today's coupling behavior stands verbatim; the orbit
// bound only fires on a row the publisher actually attested. The
// consult is workspace-scoped like the PendingInputSource beside it
// (the project's target — the pod that holds the session and publishes
// its presence).
func (s *Service) askEpisodeBudgetExhausted(ctx context.Context, workspaceID, assignee string) (exhausted bool, episodes int) {
	if s.askEpisodes == nil {
		return false, 0
	}
	cap := s.askLoopCap()
	episodes, ok := s.askEpisodes(ctx, workspaceID, assignee)
	if !ok || episodes < cap {
		return false, episodes
	}
	return true, episodes
}

// askLoopCap is the AskEpisodeCap with the raw-construction belt (a
// zero value reads as the default, never "every row exhausted" — the
// NewService clamp's mirror at the consult).
func (s *Service) askLoopCap() int {
	if s.cfg.AskEpisodeCap <= 0 {
		return AskEpisodeCapDefault
	}
	return s.cfg.AskEpisodeCap
}

// escalateAskLoop is the F2 arm's shared write (both coupling arms):
// park the row as the owner question — pending_input, origin ask_loop,
// the orbit's own dress (composeAskLoopWaitReason names the class, the
// count, and the cap). The claim token, stage, lease, assignee, and
// provenance flag are all untouched: an owner question holds the claim
// (flagged rows are never sweep victims), never kills it, never
// re-pools it. `eligible` is the caller's server-side guard (the same
// eligibility the ordinary write would demand — plus never-downgrade:
// pending_origin IS DISTINCT FROM 'ask_loop' where the stage arm can
// reach an already-escalated row). The audit event is id-keyed and
// idempotent — a re-run hits the ON CONFLICT no-op, and the row write
// is the observable. Returns whether the row actually moved.
func (s *Service) escalateAskLoop(ctx context.Context, taskID, projectID string, sys Actor, episodes int, eligible string, args ...any) (bool, error) {
	reason := composeAskLoopWaitReason(episodes, s.askLoopCap())
	tx, err := s.store.pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	tag, err := tx.Exec(ctx, `
		UPDATE tasks SET pending_input=true, pending_origin='ask_loop', wait_on='user', wait_reason=$1, updated_at=now()
		WHERE `+eligible, append([]any{reason}, args...)...)
	if err != nil {
		_ = tx.Rollback(ctx)
		return false, err
	}
	if tag.RowsAffected() == 0 {
		// Already escalated (the row is stable) or eligibility moved —
		// nothing to write, nothing to audit.
		return false, tx.Commit(ctx)
	}
	evt, err := recordEventTx(ctx, tx, projectID, "reconciler:askloop:"+taskID, "ask_loop_escalation",
		"task", taskID, sys, map[string]any{
			"task_id":         taskID,
			"origin":          PendingOriginAskLoop,
			"wait_reason":     reason,
			"ask_episodes":    episodes,
			"ask_episode_cap": s.askLoopCap(),
		})
	if err != nil {
		_ = tx.Rollback(ctx)
		return false, err
	}
	if err := s.commitPublishing(ctx, tx, evt); err != nil {
		return false, err
	}
	return true, nil
}

// rc2Drift converges external truth for anchored in_review rows. The scan
// is event-fed: only rows whose in_review transition event is newer than
// the watermark are checked (no rescan of pre-watermark anchors).
func (s *Service) rc2Drift(ctx context.Context, cutoff time.Time) (done, review, reentry int, err error) {
	rows, err := s.q().Query(ctx, `
		SELECT DISTINCT e.item_id FROM board_events e
		WHERE e.action='move_stage' AND e.created_at > $1 AND e.item_kind='task'`, cutoff)
	if err != nil {
		return 0, 0, 0, err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return 0, 0, 0, err
		}
		ids = append(ids, id)
	}
	rows.Close()

	sys := Actor{Kind: ActorSystem, Surface: SurfaceReconciler}
	for _, id := range ids {
		t, err := s.store.resolveTask(ctx, s.q(), "", id)
		if err != nil || t.Stage != StageInReview {
			continue // drifted away already (stage predicate)
		}
		// STORY-PAUSE CANDIDACY (the 2026-12-14 finding): a paused story
		// keeps NO claim candidacy — pause.go's "pause gates claiming and
		// claim MINTS" — and no forward stage-writes either (moveStageTx's
		// effectivePausedTx guard, honored here at the external-truth
		// seam: drift converges when the story resumes, never under the
		// pause). The task-level flag is the story-pause; the epic/project
		// pause parks the row through the same one-predicate rule
		// (effectivePausedTx) inside each arm's transaction below.
		if t.Paused {
			continue
		}
		prNum, ok := prAnchor(t.Tags)
		if !ok {
			continue
		}
		pr, err := s.drift.GetPullRequest(ctx, prNum)
		if err != nil {
			slog.WarnContext(ctx, "board: drift host unavailable", "task", t.ShortID, "pr", prNum, "err", err.Error())
			continue
		}
		switch {
		case pr.Merged:
			// Merged: the Done guard applies to drift exactly like any
			// other write — external truth demands a human review
			// decision, it does not override R2's self-defining Done.
			if criteriaAllMet(t) {
				tx, err := s.store.pool.Begin(ctx)
				if err != nil {
					return done, review, reentry, err
				}
				// The effective-pause gate (story-pause candidacy, the
				// 2026-12-14 finding): a paused row — itself, epic, or
				// project — converges when it resumes, never under the
				// pause (pause gates forward stage-writes; the loop-head
				// skip read the pre-tx snapshot, this re-reads at write
				// time).
				if paused, perr := s.effectivePausedTx(ctx, tx, t); perr != nil {
					_ = tx.Rollback(ctx)
					return done, review, reentry, perr
				} else if paused {
					_ = tx.Rollback(ctx)
					continue
				}
				// S8 review round 3 (the capture-point guard): the task
				// snapshot t was read OUTSIDE this transaction, and the
				// deposal below asserts ITS identity (holder, claim,
				// epoch). The UPDATE therefore requires the row's claim
				// to STILL be the snapshot's — the exact token when the
				// snapshot held a live claim, NULL when it held none. A
				// raced re-claim/verdict-bounce in the window misses
				// (RowsAffected=0): this sweep deposes NOBODY and the
				// next sweep re-reads and converges against the fresh
				// claim. The deposal's identity can never describe a
				// claim the row no longer holds.
				claimPredicate := "claim_token IS NULL"
				claimArgs := []any{t.ID}
				if t.ClaimToken != "" {
					claimPredicate = "claim_token=$2"
					claimArgs = append(claimArgs, t.ClaimToken)
				}
				tag, err := tx.Exec(ctx, `
					UPDATE tasks SET stage='done', stage_entered_at=now(),
						claim_token=NULL, claim_admission=NULL, admission_queued_at=NULL, lease_expires_at=NULL, claim_incremented_attempts=false, claim_persona=NULL,
						failure_count=0, last_attempt_failed=false, last_failure_at=NULL,
						-- a stage move resolves the flag with the move
						-- (updateStageTx's rule): a drift_review-parked row
						-- whose criteria were met while parked must not
						-- land done still flagged (review round 2,
						-- finding 4's sibling).
						pending_input=false, pending_origin=NULL,
						nudge_id=NULL, nudged_at=NULL, last_heartbeat_at=NULL
					WHERE id=$1 AND stage='in_review' AND `+claimPredicate, claimArgs...)
				if err != nil {
					_ = tx.Rollback(ctx)
					return done, review, reentry, err
				}
				if tag.RowsAffected() > 0 {
					var wrapNudge nudge
					if err := writeTransition(ctx, txQ{tx}, t.ID, StageInReview, StageDone, pr.URL, sys); err != nil {
						_ = tx.Rollback(ctx)
						return done, review, reentry, err
					}
					if _, err := unblockDependents(ctx, txQ{tx}, t.ID, true); err != nil {
						_ = tx.Rollback(ctx)
						return done, review, reentry, err
					}
					if _, _, err := s.wrapUpAwareEpicCompletion(ctx, tx, t.EpicID, &wrapNudge); err != nil {
						_ = tx.Rollback(ctx)
						return done, review, reentry, err
					}
					// The #1832 review settle rides the drift-done path
					// too (a drift-completed subject completes/parks its
					// anchored review tasks in the same transaction).
					settle := &settleOut{}
					if err := s.completeReviewTasks(ctx, tx, t, pr.URL, nil, &wrapNudge, settle); err != nil {
						_ = tx.Rollback(ctx)
						return done, review, reentry, err
					}
					evt, err := recordEventTx(ctx, tx, t.ProjectID, "reconciler:drift_done:"+t.ID, "drift_done",
						"task", t.ID, sys, map[string]any{"task_id": t.ID, "pr": prNum, "evidence": pr.URL})
					if err != nil {
						_ = tx.Rollback(ctx)
						return done, review, reentry, err
					}
					// S8: the drift-done ended the subject's own live
					// claim (external truth deposed the reviewer) — the
					// settle's anchored-review depositions ride the same
					// collection.
					subjectDeposed, subjectAbortEvt, subjectOK, derr := s.deposeTaskTx(ctx, tx, t,
						"reconciler:drift_done:"+t.ID)
					if derr != nil {
						_ = tx.Rollback(ctx)
						return done, review, reentry, derr
					}
					publish := append([]Event{evt}, settle.events...)
					if subjectOK {
						publish = append(publish, subjectAbortEvt)
					}
					done++
					if err := s.commitPublishing(ctx, tx, publish...); err != nil {
						return done, review, reentry, err
					}
					// A wrap-up minted by the drift-done drain rides its
					// spawn post-commit (the nudge carries it).
					// S8: post-commit — the drift-done is durable; abort
					// every claimant it deposed (subject + anchored
					// reviews).
					wrapNudge.fire(ctx, s)
					s.abortDeposedWorkers(ctx, settle.deposed)
					if subjectOK {
						s.abortDeposed(ctx, subjectDeposed)
					}
					for _, pid := range settle.pokes {
						s.pokeDrive(pid) // sibling projects of the subject (review r1, finding 5)
					}
				} else {
					// The stage predicate or the capture-point guard
					// missed: raced a concurrent writer (or the claim was
					// replaced after the snapshot) — converged by them or
					// by the NEXT sweep's fresh snapshot; this sweep
					// deposes nobody.
					if err := tx.Commit(ctx); err != nil {
						return done, review, reentry, err
					}
				}
			} else {
				tx, err := s.store.pool.Begin(ctx)
				if err != nil {
					return done, review, reentry, err
				}
				tag, err := tx.Exec(ctx, `
					UPDATE tasks SET pending_input=true, pending_origin='drift_review', wait_on='user', wait_reason=NULL, updated_at=now()
					WHERE id=$1 AND stage='in_review' AND NOT pending_input`, t.ID)
				if err != nil {
					_ = tx.Rollback(ctx)
					return done, review, reentry, err
				}
				if tag.RowsAffected() > 0 {
					evt, err := recordEventTx(ctx, tx, t.ProjectID, "reconciler:drift_review:"+t.ID, "drift_review",
						"task", t.ID, sys, map[string]any{"task_id": t.ID, "pr": prNum})
					if err != nil {
						_ = tx.Rollback(ctx)
						return done, review, reentry, err
					}
					review++
					if err := s.commitPublishing(ctx, tx, evt); err != nil {
						return done, review, reentry, err
					}
				} else {
					if err := tx.Commit(ctx); err != nil {
						return done, review, reentry, err
					}
				}
			}
		case pr.Closed:
			// Closed-unmerged: the one enumerated backward drift —
			// in_progress with re-claim semantics for the recorded
			// assignee (fresh token+lease, flag=false). A row with no
			// recorded identity lands backlog (never a token-less
			// in_progress row).
			tx, err := s.store.pool.Begin(ctx)
			if err != nil {
				return done, review, reentry, err
			}
			// The effective-pause gate (story-pause candidacy, the
			// 2026-12-14 finding): a paused row — itself, epic, or
			// project — keeps NO claim candidacy; the re-entry mint IS a
			// claim mint. It re-enters when it resumes (the loop-head
			// skip read the pre-tx snapshot; this re-reads at write
			// time, and the mint's own AND NOT paused closes the
			// resolve→mint race).
			if paused, perr := s.effectivePausedTx(ctx, tx, t); perr != nil {
				_ = tx.Rollback(ctx)
				return done, review, reentry, perr
			} else if paused {
				_ = tx.Rollback(ctx)
				continue
			}
			var affected bool
			var newToken string
			// A recorded identity consumes the re-spawn semantics (the
			// fresh worker receives the token in its charter); no identity
			// lands backlog (never a token-less in_progress row).
			if t.AssigneeSession != "" {
				// SLOT GATE (slots.go): the re-entry mint is a story-claim
				// mint. Blocked ⇒ skip this sweep — the row stays in_review
				// tokenless and the next sweep converges (the persona re-arm's
				// own shape). Decision logged, never silent.
				// design 0082 §4.2: the re-entry is M5 — a continuation
				// when the story holds its credit. Under the flat policy it
				// passes Admit (bounds + physical gates, a full fleet
				// included); a held re-entry is marked continuation_pending
				// and retried here every sweep.
				var reentryClass string
				if s.flatAdmission(ctx) {
					allow, cls, aerr := s.driftAdmitTx(ctx, tx, t.ID, t.ProjectID)
					if aerr != nil {
						_ = tx.Rollback(ctx)
						return done, review, reentry, aerr
					}
					if !allow {
						if err := tx.Commit(ctx); err != nil {
							return done, review, reentry, err
						}
						continue
					}
					reentryClass = cls
				} else {
					blocked, gateWS, gerr := s.storyClaimGateTx(ctx, tx, t.ProjectID)
					if gerr != nil {
						_ = tx.Rollback(ctx)
						return done, review, reentry, gerr
					}
					if blocked {
						_ = tx.Rollback(ctx)
						slog.WarnContext(ctx, "board: drift re-entry deferred — slot gate (the row stays in_review tokenless; the next sweep converges)",
							"task_id", t.ID, "project_id", t.ProjectID, "workspace_id", gateWS)
						continue
					}
					credit, cerr := continuationCreditTx(ctx, tx, t.ID)
					if cerr != nil {
						_ = tx.Rollback(ctx)
						return done, review, reentry, cerr
					}
					reentryClass = continuationClass(credit)
				}
				newToken = uuidNew()
				// S8 review round 3 (the capture-point guard, the
				// re-entry twin of drift-done's): the deposal asserts the
				// OUT-of-transaction snapshot's identity — so when the
				// snapshot held a live claim, the mint requires the row to
				// STILL hold that exact token. A raced re-claim/verdict in
				// the window misses (affected=false): nobody deposed this
				// sweep; the next sweep converges against the fresh claim.
				// S8 review round 4 (Finding 1, the symmetric arm): a
				// tokenless snapshot defends itself with claim_token IS
				// NULL — drift-done's discipline, so the record's "gains
				// the same predicate" holds for BOTH arms, and a future
				// writer that ever lands a committed tokenless
				// in_review row cannot be silently superseded by a
				// stage-only mint (unreachable today: every
				// claim-clearing write on an in_review row moves the
				// stage in the same statement — validated by the
				// round-3 skeptical pass).
				claimPredicate := " AND claim_token IS NULL"
				claimArgs := []any{t.ID, newToken, s.cfg.LeaseDuration.Seconds()}
				if t.ClaimToken != "" {
					claimPredicate = " AND claim_token=$4"
					claimArgs = append(claimArgs, t.ClaimToken)
				}
				tag, err := tx.Exec(ctx, `
					UPDATE tasks SET stage='in_progress', stage_entered_at=now(),
						claim_token=$2, lease_expires_at=now()+make_interval(secs=>$3::float8),
						claim_admission='`+reentryClass+`', continuation_credit=`+boolSQL(reentryClass == ClaimAdmitted)+`,
						continuation_pending_at=NULL, admission_queued_at=NULL,
						last_progress_at=now(), assignee_session=NULL,
						claim_incremented_attempts=false, claim_persona=NULL,
						-- The re-entry lands a NEW lease episode: resolve the
						-- flag with the move (paired form — a drift_review
						-- park reaching closed-unmerged must not violate
						-- tasks_pending_input_set, review round 2 finding 4)
						-- and reset the episode evidence slots (the typed
						-- wait clears with the mint).
						pending_input=false, pending_origin=NULL,
						nudge_id=NULL, nudged_at=NULL, last_heartbeat_at=NULL, busy_renews=0, no_advance_renews=0,
						wait_on=NULL, wait_reason=NULL
					WHERE id=$1 AND stage='in_review' AND NOT paused`+claimPredicate, claimArgs...)
				if err != nil {
					_ = tx.Rollback(ctx)
					return done, review, reentry, err
				}
				affected = tag.RowsAffected() > 0
			} else {
				// #1946: the no-identity landing keeps claim_token
				// (pre-existing) but drops the persona provenance —
				// claim_persona rides ONLY a live persona claim. Stage-
				// only predicate BY #1946's pinned design: this landing's
				// target class is the zombie-token row (claim held,
				// assignee gone) — it must land and KEEP the token
				// (the 1946 pin's explicit retention semantics), and no
				// live-claim race survives it anyway (every claim mint
				// moves the stage, so the stage predicate is the live-
				// claim guard here). S8 needs no arm: deposeTaskTx is
				// assignee-gated — no session to abort on this branch.
				tag, err := tx.Exec(ctx, `
					UPDATE tasks SET stage='backlog', stage_entered_at=now(), claim_persona=NULL,
						-- Paired-form flag resolution + episode reset (the
						-- backlog twin of finding 4: a no-identity parked
						-- row lands backlog flag-free, never a constraint
						-- violation that poisons the sweep). The typed
						-- wait clears with the move.
						pending_input=false, pending_origin=NULL,
						nudge_id=NULL, nudged_at=NULL, last_heartbeat_at=NULL,
						wait_on=NULL, wait_reason=NULL
					WHERE id=$1 AND stage='in_review'`, t.ID)
				if err != nil {
					_ = tx.Rollback(ctx)
					return done, review, reentry, err
				}
				affected = tag.RowsAffected() > 0
			}
			if affected {
				to := StageInProgress
				if newToken == "" {
					to = StageBacklog
				}
				if err := writeTransition(ctx, txQ{tx}, t.ID, StageInReview, to, pr.URL, sys); err != nil {
					_ = tx.Rollback(ctx)
					return done, review, reentry, err
				}
				evt, err := recordEventTx(ctx, tx, t.ProjectID, "reconciler:drift_reentry:"+t.ID, "drift_reentry",
					"task", t.ID, sys, map[string]any{"task_id": t.ID, "pr": prNum})
				if err != nil {
					_ = tx.Rollback(ctx)
					return done, review, reentry, err
				}
				// S8: the re-entry's fresh mint supersedes the claim the
				// in_review row held (external truth deposed the reviewer) —
				// deposed on the PRE-mint task snapshot, aborted post-commit.
				reentryDeposed, reentryAbortEvt, reentryOK, derr := s.deposeTaskTx(ctx, tx, t,
					"reconciler:drift_reentry:"+t.ID)
				if derr != nil {
					_ = tx.Rollback(ctx)
					return done, review, reentry, derr
				}
				publish := []Event{evt}
				if reentryOK {
					publish = append(publish, reentryAbortEvt)
				}
				reentry++
				if err := s.commitPublishing(ctx, tx, publish...); err != nil {
					return done, review, reentry, err
				}
				if reentryOK {
					s.abortDeposed(ctx, reentryDeposed)
				}
			} else {
				if err := tx.Commit(ctx); err != nil {
					return done, review, reentry, err
				}
			}
			if newToken != "" && affected {
				// After commit: the re-spawn delivers the token to a fresh
				// worker (merged doc: no nudges to dead sessions). Gated
				// on affected — a capture-point miss must not spawn a
				// worker for a token that never landed (the guarded
				// stamp would abort it as stillborn).
				s.spawnFor(ctx, t.ID, newToken)
			}
		}
	}
	return done, review, reentry, nil
}

// rc3Dependencies recomputes is_blocked from the edge table (RC3): a
// task is blocked iff it holds a dependency whose prerequisite is not
// done. With cancel eliminated (#1747 round 3) there is no such
// class — deleted prerequisites' edges vanish with the row, so this
// recompute is the WHOLE dependency-consistency story.
func (s *Service) rc3Dependencies(ctx context.Context) (repairs int, err error) {
	tx, err := s.store.pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	tag, err := tx.Exec(ctx, `
		UPDATE tasks t SET is_blocked = EXISTS(
			SELECT 1 FROM board_dependencies d
			JOIN tasks dep ON dep.id = d.depends_on_task_id
			WHERE d.task_id = t.id AND dep.stage <> 'done')
		WHERE t.stage <> 'done'
		  AND t.is_blocked IS DISTINCT FROM EXISTS(
			SELECT 1 FROM board_dependencies d
			JOIN tasks dep ON dep.id = d.depends_on_task_id
			WHERE d.task_id = t.id AND dep.stage <> 'done')`)
	if err != nil {
		return 0, err
	}
	repairs = int(tag.RowsAffected())
	if err := s.commitPublishing(ctx, tx); err != nil {
		return 0, err
	}
	return repairs, nil
}

// rc4Net completes epics whose done-transition events were missed by the
// in-transaction check (event-fed off the watermark; never a zero-non-
// terminal state scan).
func (s *Service) rc4Net(ctx context.Context, cutoff time.Time) (int, error) {
	rows, err := s.q().Query(ctx, `
		SELECT DISTINCT t.epic_id, t.project_id FROM board_events e
		JOIN tasks t ON t.id = e.item_id
		WHERE e.created_at > $1 AND e.action IN ('move_stage','drift_done') AND e.item_kind='task'`, cutoff)
	if err != nil {
		return 0, err
	}
	type epicRef struct{ id, project string }
	var epics []epicRef
	for rows.Next() {
		var r epicRef
		if err := rows.Scan(&r.id, &r.project); err != nil {
			rows.Close()
			return 0, err
		}
		epics = append(epics, r)
	}
	rows.Close()

	sys := Actor{Kind: ActorSystem, Surface: SurfaceReconciler}
	n := 0
	for _, r := range epics {
		tx, err := s.store.pool.Begin(ctx)
		if err != nil {
			return n, err
		}
		var wrapNudge nudge
		flipped, _, err := s.wrapUpAwareEpicCompletion(ctx, tx, r.id, &wrapNudge)
		if err != nil {
			_ = tx.Rollback(ctx)
			return n, err
		}
		if flipped {
			evt, err := recordEventTx(ctx, tx, r.project, "reconciler:epic_complete:"+r.id, "epic_complete",
				"epic", r.id, sys, map[string]any{"epic_id": r.id})
			if err != nil {
				_ = tx.Rollback(ctx)
				return n, err
			}
			n++
			if err := s.commitPublishing(ctx, tx, evt); err != nil {
				return n, err
			}
		} else {
			if err := tx.Commit(ctx); err != nil {
				return n, err
			}
		}
		// A wrap-up minted by the net's drain rides its spawn
		// post-commit (the reconciler's own re-claim pass is the
		// backstop if the spawn seam is absent here).
		wrapNudge.fire(ctx, s)
	}
	return n, nil
}

// Start runs the periodic sweep until ctx is canceled (the app's
// root-context cancel; any API replica can run it — SKIP LOCKED + guarded
// writes arbitrate multi-replica safety without leader election, the
// workflow-engine lifecycle pattern). A sweep error logs and the cadence
// continues: convergence is the contract, not an error-free pass.
func (r *Reconciler) Start(ctx context.Context) error {
	interval := r.svc.cfg.SweepInterval
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
			res, err := r.Sweep(ctx)
			if err != nil {
				slog.WarnContext(ctx, "board: reconciler sweep failed (next pass converges)",
					"error", err.Error())
				continue
			}
			if res.Reclaims+res.PersonaReclaims+res.DriftDone+res.DriftReview+res.DriftReentry+res.DepRepairs+
				res.PendingStaged+res.Resumes+res.AskLoopEscalations+res.EpicCompletions > 0 {
				slog.InfoContext(ctx, "board: reconciler sweep",
					"reclaims", res.Reclaims, "persona_reclaims", res.PersonaReclaims,
					"drift_done", res.DriftDone, "drift_review", res.DriftReview,
					"drift_reentry", res.DriftReentry, "dep_repairs", res.DepRepairs,
					"pending_staged", res.PendingStaged,
					"resumes", res.Resumes,
					"ask_loop_escalations", res.AskLoopEscalations,
					"epic_completions", res.EpicCompletions)
			}
		}
	}
}

// ladderRefs is the v2 ladder's ask-half input: the assignees worth
// consulting THIS sweep (the v3 victims are excluded — their consult
// is the presence store, 0073 §3.4). A paused row is exempt from every
// arm (#2100-R3), so it gets no observation consult either — the arms
// it skips are exactly the arms that consume the read.
func ladderRefs(victims []victim) []AssigneeRef {
	refs := make([]AssigneeRef, 0, len(victims))
	for _, v := range victims {
		if v.assignee != "" && !v.paused {
			refs = append(refs, AssigneeRef{SessionID: v.assignee, NudgeID: v.nudgeID})
		}
	}
	return refs
}

// ladderLapseReason names the victims that skip EVERY ladder arm and
// lapse straight to the reclaim write ("" = the ladder decides).
// PAUSED wins over IDENTITY-LESS: a halted worker was never asked
// whether it was alive, whatever its assignee column holds.
func ladderLapseReason(v victim) string {
	if v.paused {
		return ReclaimReasonPausedLapse
	}
	if v.assignee == "" {
		return ReclaimReasonNoAssignee
	}
	return ""
}

// applyRenewTx writes one ladder renewal and mints its #2100-R4 audit
// row (the ladder used to renew silently — see the renew arm's note).
// The two quiet outcomes are DIFFERENT and must not be conflated:
//
//   - landed=false — the arm never touched the row: the UPDATE's stage
//     guard lost the race to a superseding writer. Nothing written, no
//     event, no counter tick (the freeze arm's converged-by-them
//     discipline).
//   - landed=true with an empty Event — the renewal LANDED (write and
//     counter are real) but this exact decision was already on the
//     trail: the deterministic id + ON CONFLICT DO NOTHING
//     (recordEventTx). The caller publishes nothing — a re-swept
//     decision never double-posts — while the durable trail keeps its
//     single row.
func (s *Service) applyRenewTx(ctx context.Context, tx pgx.Tx, sys Actor, v victim,
	source string, busyOnly, hbNoMotion bool, renewFor time.Duration) (Event, bool, error) {
	var (
		renewedUntil              time.Time
		busyAfter, noAdvanceAfter int32
	)
	// #2128 belt: the renewal write re-checks the fresh-due-mark
	// predicate AT WRITE TIME under the row lock (the house discipline —
	// no lookup-then-write authority; the decision arm above zeroes the
	// evidence, this belt refuses the write). The NOT(...) arm holds the
	// write-time predicate's inputs: a row with a LIVE sentinel is never
	// fresh (the reaction/heartbeat arms renew sentinel-carrying rows by
	// design), a NULL-lease row is never fresh (COALESCE to -infinity —
	// the NULL-lease belt predates due-marks and must keep renewing),
	// and at lag=0 the threshold is now(), which no victim's past stamp
	// clears — the disabled posture is byte-identical to pre-#2128.
	// Refusal renders landed=false: nothing written, no event, no
	// counter — converged by the superseding writer (the sweep's next
	// pass re-decides; the decision arm routes fresh rows to the nudge
	// arm long before this can fire from THIS sweep, so a refusal here
	// means a future arm bypassed the decision-side guard and the belt
	// caught it).
	err := tx.QueryRow(ctx, `
		UPDATE tasks SET lease_expires_at=now()+make_interval(secs=>$2::float8),
			last_renewed_at=now(), nudge_id=NULL, nudged_at=NULL, updated_at=now(),
			busy_renews=CASE WHEN $3::bool THEN busy_renews+1 ELSE 0 END,
			no_advance_renews=CASE WHEN $4::bool THEN no_advance_renews+1 ELSE 0 END
		WHERE id=$1 AND stage='in_progress'
		  AND NOT (nudge_id IS NULL
			AND COALESCE(lease_expires_at, '-infinity'::timestamptz)
				> now() - make_interval(secs=>$5::float8))
		RETURNING lease_expires_at, busy_renews, no_advance_renews`,
		v.id, renewFor.Seconds(), busyOnly, hbNoMotion,
		s.cfg.dueMarkObservationLagOrDefault().Seconds()).
		Scan(&renewedUntil, &busyAfter, &noAdvanceAfter)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return Event{}, false, nil
		}
		return Event{}, false, err
	}
	// The two-clock facts the trail needs to answer "why is this claim
	// still alive": the expiry this renewal replaced and the one it
	// minted (one clock domain — the engine's own), plus the two budget
	// counters AS THIS RENEWAL LEFT THEM (an orbit reads as those
	// counters climbing to their caps).
	evt, err := recordEventTx(ctx, tx, v.project, "reconciler:renew:"+v.id+":"+v.episode, "renew",
		"task", v.id, sys,
		map[string]any{"task_id": v.id, "source": source,
			"lapsed_lease_expires_at": v.episode,
			"lease_expires_at":        renewedUntil.UTC().Format(time.RFC3339),
			"busy_renews":             int(busyAfter),
			"no_advance_renews":       int(noAdvanceAfter)})
	if err != nil {
		return Event{}, false, err
	}
	return evt, true, nil
}

// deliverLadderNudges is #2129's fix: the nudge arm's stamp+delivery
// pass, run strictly AFTER the RC1 transaction commits. Per outbound
// sentinel, in order:
//
//  1. STAMP-FIRST short transaction: nudge_id/nudged_at + the
//     measure-window lease extension, committed BEFORE the sentinel is
//     delivered. The heartbeat handler's response-arm predicate
//     (nudge_id IS NOT NULL) evaluates against committed state, so the
//     slot must be visible for the ENTIRE life of the delivered
//     sentinel: a response can only be CAUSED by a delivery, which
//     happens after the stamp commits — the response arm by causality,
//     never the advisory arm, whatever the timing (the probe's
//     sub-second responses included). GREATEST guards the extension: a
//     row a concurrent writer already renewed keeps the longer lease
//     (the old in-transaction stamp could not race, this one can).
//  2. DELIVER the sentinel (the same nudger seam — bus first, v1
//     fast-fail; the payload's lapse attribution is unchanged).
//     3a. Delivered: the sentinel-keyed audit row, in its own short
//     transaction (same id scheme as before — deterministic, unique
//     per episode, re-sweep-idempotent).
//     3b. Delivery failed: the honest fallback, byte-identical to the
//     wall-clock reclaim arm's write (overlay + accounting +
//     transition + reclaim event, reason nudge_delivery_failed) in its
//     own short transaction, guarded on OUR sentinel id so it only
//     ever clears the slot this pass stamped — never a phantom nudge.
//
// Ordering guarantees, in one place:
//
//   - A sweep whose transaction FAILED delivers nothing (this pass
//     runs only after a successful commit) — the aborted-sweep orphan,
//     where a rolled-back sweep left a live sentinel with no slot, is
//     unreachable. Pinned: TestPin_2129_AbortedSweepDeliversNoSentinel.
//   - A canceled sweep context stops the pass before the NEXT nudge
//     and fails any in-flight leg — no half-state: an unstarted or
//     half-stamped victim simply lapses to the next sweep.
//   - A stamp that finds the row moved (stage guard, 0 rows) skips
//     the delivery — converged by the superseding writer.
func (s *Service) deliverLadderNudges(ctx context.Context, outbound []outboundNudge, sys Actor) (int, []LeaseEvent) {
	if len(outbound) == 0 || s.nudger == nil {
		return 0, nil
	}
	applied := 0
	var mu sync.Mutex
	var events []LeaseEvent
	var wg sync.WaitGroup
	// #2535 defense-in-depth: nudgeDeliveryConcurrencyOrDefault clamps
	// to boardNudgeDeliveryConcurrency by default (unchanged behavior)
	// but lets a deployment with a smaller board-pool MaxConns bound
	// concurrent connection holds below it explicitly.
	sem := make(chan struct{}, s.cfg.nudgeDeliveryConcurrencyOrDefault())
	for _, pn := range outbound {
		if ctx.Err() != nil {
			// Canceled sweep: stop arming new sentinels — the remaining
			// victims lapse to the next sweep (still expired, still
			// quiet, no slot written).
			break
		}
		wg.Add(1)
		go func(pn outboundNudge) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			if ctx.Err() != nil {
				return
			}
			if !s.stampLadderNudgeTx(ctx, pn) {
				// The row moved (or the stamp failed loudly): no
				// delivery — converged by the superseding writer, or
				// lapsed to the next sweep.
				return
			}
			mu.Lock()
			applied++
			mu.Unlock()
			if err := s.nudger(ctx, pn.v.assignee, NudgePayload{
				NudgeID: pn.id, TaskID: pn.v.id, TaskShortID: pn.v.shortID,
				// The lapse arm's attribution rides the payload (#2043
				// R3): a sentinel armed on a stale progress clock says
				// so, so the harness-side sentinel and any bus
				// projection distinguish "you were quiet" from "you
				// have not evidenced progress in N minutes".
				Reason: nudgeReasonFor(pn.v),
			}); err != nil {
				// Delivery could not be attempted (bounce/transport):
				// undecidable this sweep — the honest wall-clock path,
				// never a phantom nudge state claiming a sentinel that
				// never landed. The overlay clears OUR stamp only. The
				// verbatim cause rides the audit row (the LOUD-failure
				// discipline — boundedCause).
				s.reclaimFailedNudgeTx(ctx, pn, sys, err, func(ev LeaseEvent) {
					mu.Lock()
					defer mu.Unlock()
					events = append(events, ev)
					applied++
				})
				return
			}
			s.recordNudgeDeliveredTx(ctx, pn, sys)
		}(pn)
	}
	wg.Wait()
	return applied, events
}

// nudgeOrdinalAnchorTx reads the assignee's presence reaction_seq AT
// STAMP TIME, inside the stamp's own short transaction — BEFORE the
// slot write and long before the delivery (the markNudge doctrine: an
// anchor that precedes its sentinel can only err false-alive, and a
// tool call in the anchor-to-delivery gap is genuine activity anyway —
// bounded at one measure window). NULL (no authority row — a session
// that never published, a consult failure, or a v2 workspace) is the
// honest unmeasured ordinal: the v3 reaction rung never evaluates an
// unanchored silence (the no-evidence floor). Shared by the ladder's
// stamp (stampLadderNudgeTx) and the quiet-threshold wake's stamp
// (quiet_wake.go) — the anchor's one read, both sentinels' anchor.
func (s *Service) nudgeOrdinalAnchorTx(ctx context.Context, tx pgx.Tx, workspaceID, shortID, assignee string) *int64 {
	// #2535 fix: ladderV3ActiveQ with txQ{tx} rides THIS transaction's
	// own connection instead of ladderV3Active's fresh board-pool
	// acquire. The caller (stampLadderNudgeTx / stampQuietWakeTx) is
	// already holding a connection from this same pool via its own
	// Begin(); a second acquire from inside that held transaction is
	// exactly the deadlock issue #2535 reported — N concurrent
	// deliveries each hold slot 1 waiting on a slot 2 that no
	// goroutine ever releases once N >= the pool's MaxConns, with no
	// deadline on the acquire.
	if !s.ladderV3ActiveQ(ctx, txQ{tx}, workspaceID) {
		return nil
	}
	var a *int64
	if qerr := tx.QueryRow(ctx, `
		SELECT sp.reaction_seq FROM session_presence sp
		WHERE sp.workspace_id=$1::uuid AND sp.harness=$2
		  AND (sp.session_id=$3
		       OR sp.session_id IN (SELECT si.session_id FROM session_index si
		                            WHERE si.workspace_id=$1::text
		                              AND lower(si.short_id)=lower($3)
		                              AND si.deleted_at IS NULL))`,
		workspaceID, PresenceHarnessOpencode, assignee).Scan(&a); qerr != nil &&
		!errors.Is(qerr, pgx.ErrNoRows) {
		slog.WarnContext(ctx, "board: nudge ordinal anchor consult failed (unanchored sentinel — the no-evidence floor)",
			"task", shortID, "workspace", workspaceID, "assignee", assignee, "err", qerr.Error())
		return nil
	}
	return a
}

// boundedCause caps a delivery-failure cause's text for the audit
// row's payload (the diagnostic excerpt discipline — 512 bytes, the
// same bound the wake worker's ledger uses).
func boundedCause(err error) string {
	if err == nil {
		return ""
	}
	msg := err.Error()
	if len(msg) > 512 {
		return msg[:512]
	}
	return msg
}

// stampLadderNudgeTx commits the delivery-time nudge slot: nudge_id,
// nudged_at, and the measure-window extension — the #2129 contract's
// first half. Returns false when the row moved (converged by the
// superseding writer) or the write failed (fail-open: the victim
// lapses to the next sweep — never a delivery without a slot).
//
// #2535 defense-in-depth: the whole stamp (acquire through commit)
// runs under a bounded sub-context — nudgeAcquireTimeoutOrDefault,
// default 15s — so board-pool exhaustion from ANY cause (not just the
// double-acquire this issue's primary fix closes) fails loudly via the
// WARN log lines below and lapses the row to the next sweep, instead
// of hanging this goroutine (and therefore deliverLadderNudges'
// wg.Wait(), and therefore the whole sweep) on an acquire with no
// deadline of its own.
func (s *Service) stampLadderNudgeTx(ctx context.Context, pn outboundNudge) bool {
	ctx, cancel := context.WithTimeout(ctx, s.cfg.nudgeAcquireTimeoutOrDefault())
	defer cancel()
	tx, err := s.store.pool.Begin(ctx)
	if err != nil {
		slog.WarnContext(ctx, "board: nudge stamp tx failed (row lapses to next sweep)",
			"task", pn.v.shortID, "err", err.Error())
		return false
	}
	defer func() { _ = tx.Rollback(ctx) }()
	anchor := s.nudgeOrdinalAnchorTx(ctx, tx, pn.v.ws, pn.v.shortID, pn.v.assignee)
	tag, err := tx.Exec(ctx, `
		UPDATE tasks SET nudge_id=$2, nudged_at=now(), nudge_reaction_seq=$4,
			lease_expires_at=GREATEST(lease_expires_at, now()+make_interval(secs=>$3::float8)),
			updated_at=now()
		WHERE id=$1 AND stage='in_progress' AND NOT pending_input`,
		pn.v.id, pn.id, s.cfg.nudgeMeasureWindowOrDefault().Seconds(), anchor)
	if err != nil {
		slog.WarnContext(ctx, "board: nudge stamp failed (row lapses to next sweep)",
			"task", pn.v.shortID, "err", err.Error())
		return false
	}
	if tag.RowsAffected() == 0 {
		// The row left in_progress between the sweep commit and this
		// stamp (a stage move, a concurrent reclaim), or declared a
		// user-wait (#2203: the freeze's NUDGE arm — a wait landing in
		// the scan-to-stamp gap is never overridden by a sentinel):
		// delivering now would arm a sentinel for a row that is no
		// longer the ladder's to ask — skip, converged by them.
		return false
	}
	if err := tx.Commit(ctx); err != nil {
		slog.WarnContext(ctx, "board: nudge stamp commit failed (row lapses to next sweep)",
			"task", pn.v.shortID, "err", err.Error())
		return false
	}
	return true
}

// recordNudgeDeliveredTx writes the sentinel-keyed nudge audit row
// AFTER the delivery succeeded (the old in-transaction event claimed
// nothing the delivery had not already confirmed; post-#2129 the
// ordering is explicit): deterministic, unique per episode,
// re-sweep-idempotent via ON CONFLICT DO NOTHING. Fail-open — a lost
// audit row never blocks the ladder.
func (s *Service) recordNudgeDeliveredTx(ctx context.Context, pn outboundNudge, sys Actor) {
	tx, err := s.store.pool.Begin(ctx)
	if err != nil {
		slog.WarnContext(ctx, "board: nudge event tx failed (audit gap only)",
			"task", pn.v.shortID, "err", err.Error())
		return
	}
	defer func() { _ = tx.Rollback(ctx) }()
	evt, err := recordEventTx(ctx, tx, pn.v.project, "reconciler:nudge:"+pn.v.id+":"+pn.id, "nudge",
		"task", pn.v.id, sys, map[string]any{"task_id": pn.v.id, "nudge_id": pn.id})
	if err != nil {
		slog.WarnContext(ctx, "board: nudge event write failed (audit gap only)",
			"task", pn.v.shortID, "err", err.Error())
		return
	}
	if err := s.commitPublishing(ctx, tx, evt); err != nil {
		slog.WarnContext(ctx, "board: nudge event commit failed (audit gap only)",
			"task", pn.v.shortID, "err", err.Error())
	}
}

// reclaimFailedNudgeTx is the delivery-failure fallback, run in its
// own short transaction: the wall-clock reclaim arm's write
// byte-for-byte (overlay + #1813 accounting + cooldown + transition +
// deterministic reclaim event, reason nudge_delivery_failed), guarded
// on OUR sentinel id so it only reclaims the row this pass stamped.
// A guard miss (0 rows) means a concurrent writer already converged
// the row — most commonly the worker's own response clearing the slot
// between the failed send and this write: nothing to do. cause rides
// the audit row's payload (the LOUD-failure discipline, the
// 2026-12-16 live-vs-restored leg: a wake that died on a
// restored-but-not-running session leaves its VERBATIM cause on the
// trail, not just a warn log line).
func (s *Service) reclaimFailedNudgeTx(ctx context.Context, pn outboundNudge, sys Actor, cause error, emit func(LeaseEvent)) {
	tx, err := s.store.pool.Begin(ctx)
	if err != nil {
		slog.WarnContext(ctx, "board: nudge delivery-failure reclaim tx failed (row lapses to next sweep)",
			"task", pn.v.shortID, "err", err.Error())
		return
	}
	defer func() { _ = tx.Rollback(ctx) }()
	tag, err := tx.Exec(ctx, `
		UPDATE tasks SET stage='backlog', stage_entered_at=now(),
			claim_token=NULL, claim_admission=NULL, admission_queued_at=NULL, lease_expires_at=NULL, assignee_session=NULL, implementer_session=NULL,
			claim_incremented_attempts=false, claim_persona=NULL,
			nudge_id=NULL, nudged_at=NULL, last_heartbeat_at=NULL,
			wait_on=NULL, wait_reason=NULL,
			last_attempt_failed=true, failure_count=failure_count+1, last_failure_at=now(),
			cooldown_until=now()+make_interval(secs=>$2::float8)
		WHERE id=$1 AND stage='in_progress' AND nudge_id=$3 AND NOT pending_input`,
		pn.v.id, s.cfg.failureBackoff(int(pn.v.failures)+1).Seconds(), pn.id)
	if err != nil {
		slog.WarnContext(ctx, "board: nudge delivery-failure reclaim failed (row lapses to next sweep)",
			"task", pn.v.shortID, "err", err.Error())
		return
	}
	if tag.RowsAffected() == 0 {
		return // converged by the superseding writer (a response, a stage move, a reclaim, a declared wait)
	}
	if err := writeTransition(ctx, txQ{tx}, pn.v.id, StageInProgress, StageBacklog, "", sys); err != nil {
		slog.WarnContext(ctx, "board: nudge delivery-failure transition failed (row lapses to next sweep)",
			"task", pn.v.shortID, "err", err.Error())
		return
	}
	evt, err := recordEventTx(ctx, tx, pn.v.project, "reconciler:reclaim:"+pn.v.id+":"+pn.v.episode, "reclaim",
		"task", pn.v.id, sys,
		map[string]any{"task_id": pn.v.id, "failure_count": pn.v.failures + 1,
			"last_attempt_failed": true, "last_failure_at": time.Now().UTC(),
			"cause": boundedCause(cause)})
	if err != nil {
		slog.WarnContext(ctx, "board: nudge delivery-failure event failed (row lapses to next sweep)",
			"task", pn.v.shortID, "err", err.Error())
		return
	}
	// S8 (review round 5): this fallback is a platform-initiated claim
	// ending — the guarded UPDATE above cleared the claim (the nudge
	// slot's own epoch; a superseding writer missed). "Believed
	// undeliverable" is not "stopped": a transient 5xx/timeout on the
	// sentinel POST may belong to an alive-but-slow worker (the
	// incident's exact shape), so the deposed holder is deposeTx'd here
	// like every other reclaim arm — the audit row rides THIS
	// transaction (pointer: the reclaim event's deterministic id just
	// recorded), the delivery is post-commit below. pn.v.assignee is
	// the victim scan's captured identity (guard (d): never a re-read).
	var deposed deposedWorker
	publish := []Event{evt}
	if d, aevt, ok, derr := s.deposeTx(ctx, tx, pn.v.project, pn.v.id, pn.v.episode, pn.v.assignee,
		"reconciler:reclaim:"+pn.v.id+":"+pn.v.episode); derr != nil {
		slog.WarnContext(ctx, "board: nudge delivery-failure deposal failed (row lapses to next sweep)",
			"task", pn.v.shortID, "err", derr.Error())
		return
	} else if ok {
		deposed = d
		publish = append(publish, aevt)
	}
	// The kill-test seam (fpNudgeReclaimCommit): a fault here returns
	// BEFORE the commit, and the deferred Rollback discards the overlay
	// + transition + event exactly as a failed COMMIT would — the
	// pinned shape of a commit failure on this branch. The deposal
	// rides the same rollback: a faulted commit aborts NOBODY.
	if err := s.failAt(ctx, fpNudgeReclaimCommit); err != nil {
		return
	}
	if err := s.commitPublishing(ctx, tx, publish...); err != nil {
		slog.WarnContext(ctx, "board: nudge delivery-failure commit failed (row lapses to next sweep)",
			"task", pn.v.shortID, "err", err.Error())
		// The reclaim did NOT land: the overlay, the transition, and the
		// event all rolled back with this transaction — emit nothing and
		// count nothing (the file's post-commit-emission discipline: the
		// sink never projects a decision the transaction rolled back).
		// The stamped slot survives (its own short transaction committed
		// before the delivery), so the row is measure-armed and lapses
		// to the next sweep's re-decide — the log line's honest outcome.
		return
	}
	emit(LeaseEvent{
		Kind: LeaseEventReclaimed, TaskID: pn.v.id, TaskShortID: pn.v.shortID, ProjectID: pn.v.project,
		Assignee: pn.v.assignee, Reason: ReclaimReasonDeliveryFailed, FailureCount: pn.v.failures + 1,
	})
	// S8: post-commit — the fallback's reclaim is durable; the deposed
	// holder's generation is cut now (best-effort, the 409 remains the
	// authority — the same belt every other reclaim arm wears).
	s.abortDeposed(ctx, deposed)
}

// --- RC6: terminal-archive convergence (#2265 M1) ------------------------

// fpRC6Pre is the phase's fault seam (the kill-test pattern: a fault
// here aborts only this phase; the next sweep converges).
const fpRC6Pre = "rc6.pre"

// rc6TerminalArchives is the M1 backstop (design 0076 §3.4): every row
// that became TERMINAL since the watermark converges its session
// archive — the hook is the low-latency path, THIS is the truth. Scope:
// the terminal events the watermark already tracks (the RC4 net's
// action vocabulary — move_stage / review_verdict / escalate / wedge /
// drift_done / review_complete), joined to the row's PERSISTED identity
// columns (the done arms retain both). A failed row whose identity was
// cleared by the terminal write recovers the worker's session from the
// transition row's ACTOR (board_transitions carries the worker's
// session context — the design's "audit snapshot" recovery). The verb
// is idempotent end-to-end: SetArchived no-ops, the event ids are
// deterministic (ON CONFLICT DO NOTHING), the census re-runs and never
// re-archives a session that holds a live claim. Never fails the sweep
// for a hygiene row (the spawn-fire scan's posture): a per-row failure
// logs and the row retries next pass.
func (s *Service) rc6TerminalArchives(ctx context.Context, cutoff time.Time) (int, error) {
	if s.archiver == nil {
		return 0, nil // seam unwired: the phase is inert (today's semantics)
	}
	rows, err := s.q().Query(ctx, `
		SELECT DISTINCT t.id::text, COALESCE(t.short_id,''), t.project_id::text, t.attempts,
			COALESCE(t.assignee_session,''), COALESCE(t.implementer_session,'')
		FROM board_events e
		JOIN tasks t ON t.id = e.item_id
		WHERE e.created_at > $1
		  AND e.item_kind = 'task'
		  AND e.action IN ('move_stage','review_verdict','escalate','wedge','drift_done','review_complete')
		  AND t.stage IN ('done','failed')`, cutoff)
	if err != nil {
		return 0, err
	}
	type termRow struct {
		id, short, project    string
		attempts              int
		assignee, implementer string
	}
	var terms []termRow
	for rows.Next() {
		var r termRow
		if err := rows.Scan(&r.id, &r.short, &r.project, &r.attempts, &r.assignee, &r.implementer); err != nil {
			rows.Close()
			return 0, err
		}
		terms = append(terms, r)
	}
	rows.Close()

	n := 0
	for _, r := range terms {
		cands := []sessionArchive{}
		for _, session := range []string{r.assignee, r.implementer} {
			if session == "" {
				continue
			}
			cands = append(cands, sessionArchive{
				taskID: r.id, taskShort: r.short, projectID: r.project,
				session: session, attempts: r.attempts, reason: ArchiveReasonDone,
			})
		}
		if len(cands) == 0 {
			// Cleared identity (the failed arms): recover the worker's
			// session from the terminal transition's actor context —
			// the crash-window belt for the hook's in-tx capture.
			recovered, err := s.recoverFailedSession(ctx, r.id)
			if err != nil {
				slog.WarnContext(ctx, "board: RC6 failed-session recovery read failed — row retries next pass",
					"task_id", r.id, "err", err.Error())
				continue
			}
			if recovered != "" {
				cands = append(cands, sessionArchive{
					taskID: r.id, taskShort: r.short, projectID: r.project,
					session: recovered, attempts: r.attempts, reason: ArchiveReasonFailed,
				})
			}
		}
		before := len(cands)
		performed := s.archiveSessions(ctx, cands)
		n += performed // archives PERFORMED (r0 #4: verb successes, not candidates examined — the census may defer some of `before`)
		if performed < before {
			slog.DebugContext(ctx, "board: RC6 pass deferred some terminal candidates (census live-claims or verb failures — the next sweep re-runs them idempotently)",
				"examined", before, "performed", performed)
		}
	}
	return n, nil
}

// recoverFailedSession reads the newest →failed transition's ACTOR
// session context for a row whose identity columns were cleared by the
// terminal write (board_transitions.actor carries the acting worker's
// session_id — writeTransition's actorViewOf). System-actor verdicts
// (the wedge, the escalations) carry no session: those sites collect
// their candidates in-transaction instead; the recovery answers ""
// honestly and the row converges through the in-tx path or the #1966
// retainer.
func (s *Service) recoverFailedSession(ctx context.Context, taskID string) (string, error) {
	var session string
	err := s.q().QueryRow(ctx, `
		SELECT COALESCE(actor->>'session_id','')
		FROM board_transitions
		WHERE task_id=$1 AND to_stage='failed'
		ORDER BY id DESC LIMIT 1`, taskID).Scan(&session)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return session, err
}
