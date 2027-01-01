--------------------------- MODULE SprintBoard ---------------------------
(***************************************************************************
 * A TLA+ model of the LLMSafeSpaces Sprint Board orchestration engine.
 * See README.md for the mapping from actions/invariants to the production
 * machinery and the live-incident classes each invariant pins.
 *
 * The 2026-12-15 incident classes this model pins (the mapping convention:
 * every invariant below names the class it structurally excludes):
 *
 *   IC-SG1  the slot gate / oversubscription: in_use is counted against
 *           worker_slots at every STORY-claim mint (the dispatch's mints:
 *           the engine claim and the re-claim) and released at every
 *           story-claim clear; two 24h leases from refresh-killed
 *           sessions held both slots. REVIEWER MINTS ARE NOT SLOT
 *           MEMBERS (#2339 deliverable 3, decided — pkg/board/slots.go:
 *           "REVIEWER CLAIMS ARE NOT PROJECT-SLOT MEMBERS"): a reviewer
 *           claim rides the row's lifecycle tail and consumes WORKSPACE
 *           fleet capacity, out of this per-project model's slot
 *           arithmetic (composable — the fleet counter is a different
 *           cell). Pinned by SlotSanity, NoClaimWhenFull,
 *           SlotCounterTracksClaims (#2339: "in_use never exceeds
 *           worker_slots" — the ONE occupancy arithmetic, every consumer).
 *
 *   IC-SG2  the 8-hour dispatch starvation: the dead-lease wedge (the
 *           dispatcher minted zero claims while ready work starved) is
 *           unstalled ONLY by the resume-time lease reconcile — a Resume
 *           reaps leases whose holder sessions are gone BEFORE the
 *           dispatch resumes (the model's idealization: production's
 *           phantom reap runs on sweep cadence, the first sweep after
 *           resume — pkg/board/phantom_reap.go — and the drive re-enters
 *           the scan after resume; the model collapses the sweep delay,
 *           and the slot gate covers the interim) — plus a fair
 *           dispatch. Pinned by the ResumeUnstarves liveness property.
 *
 *   IC-SG3  the idle-suspend heuristic firing on the INDUCED idleness
 *           (the starvation made the board look idle and the heuristic
 *           suspended a workspace with pending work). Pinned by
 *           SuspendVeto — the board-state veto: the heuristic's suspend
 *           never fires with pending non-terminal rows (external/user
 *           suspends legitimately carry pending work and are NOT the
 *           heuristic's subject).
 *
 *   IC-SG4  the dispatch-vs-done race: a worker minted 2m36s after done
 *           settled (#2339's stage predicates at EVERY claim-mint write).
 *           Pinned by NoClaimOnTerminal: a done/failed row never holds a
 *           claim — no mint path reaches a terminal row.
 *
 * The 2026-12-27 typed-wait incident class:
 *
 *   IC-EW   a worker that declared board_wait{waitOn:event,
 *           condition:ci_green(2579)} and sat 4h+ on a saturated CI queue
 *           was escalated stuck_turn twice (the event-wait was a full
 *           ladder citizen: the lapse nudged, the tool answer past the
 *           advance-lapse bound escalated). An ACTIVE, non-expired
 *           event-wait now holds the lease (pkg/board/event_wait_hold.go):
 *           no lapse, no wedge, no stuck_turn - and the max-wait bound
 *           still escalates (wait expired, claim held). Pinned by
 *           NoEscalationWhileWaitingOnEvent, EventWaitExpiryEscalates and
 *           EventWaitAgingResumes (born-red: NEG_EventWaitNoHold /
 *           NEG_EventWaitUnbounded).
 *
 * The 2026-12-29 refused-verdict incident class:
 *
 *   IC-RV   a reviewer's fail verdict on a project at worker_slots: the
 *           bounce re-claim passed the slot gate and was refused (a
 *           recorded 200 outcome, applied=false); nothing held the idle
 *           reviewer's claim, the stale-lease reaper took it with a
 *           strike, and fresh reviewers re-failed the story up to the
 *           cap (tsk-dual-snorkel-covers: 4 reaps in 23 min). The approve
 *           twin: an unmet criterion refused every approve by the Done
 *           guard (tsk-wooden-nutmeg-stencils). THE FIXES: a reviewer
 *           claim that ANSWERED with a refused verdict is reaped WITHOUT
 *           a strike (RefusedVerdictNoStrike), and - the owner's
 *           2026-12-30 simplification (tsk-torrid-pulley-types), which
 *           replaces #2720's slot-gate-exempt bounce - a fail verdict
 *           mints NOTHING: it ends the reviewer claim and RE-QUEUES the
 *           story to backlog (FailRequeue), where it is picked ahead of
 *           never-started backlog, FIFO among the re-queued
 *           (RequeuePriority), through the normal slot gate (SlotSanity,
 *           NoClaimWhenFull - no exemption, no overshoot). The loop is
 *           bounded by the per-story review-round cap (RoundCapTerminus:
 *           failed for a human). Pinned by FailVerdictNeverRefused,
 *           ValidFailNeverCostsAStrike, RefusedVerdictNeverCostsAStrike,
 *           RequeuePriority and RequeuedEventuallyRepicked (born-red:
 *           NEG_RequeueNeverRepicked / NEG_RefusedVerdictStrike). The
 *           other direction - a never-started story is not starved by
 *           requeues - needs an unbounded requeue loop this token-bounded
 *           model cannot express; RequeueFairness.tla checks both
 *           directions with the cap (born-red NEG_RequeueUncapped).
 *
 *   IC-RW   a REVIEWER on an in_review claim waited for CI and went idle;
 *           board_wait refused event-waits outside in_progress, so the
 *           stale-lease reaper took the idle reviewer 300s after its claim
 *           clock (+1 strike) and every replacement hit the same wall up
 *           to the cap (tsk-tonal-sitar-generates, 2026-12-29). THE FIX:
 *           the reviewer may declare an event-wait on its in_review claim;
 *           while active the reap arms hold it (ReviewerEventWaitHold),
 *           the lease sweep holds it (the role-agnostic Sheltered), the
 *           bound releases it, and the reviewer's verdict clears it.
 *           Pinned by NoEscalationWhileWaitingOnEvent (its no-clear
 *           clause), EventWaitWellFormed (a verdict leaves no wait) and
 *           EventWaitAgingResumes (born-red: NEG_ReviewerEventWaitReaped).
 *
 * The 2026-12-30 phantom-reap-of-a-waiter class:
 *
 *   IC-PW   a reviewer idled on CI (a declared event-wait) past the #1966
 *           worker retainer's 1h grace; the retainer hard-deleted its
 *           session (and the session_index row), and the phantom reap
 *           struck the LIVE claim. THE FIXES: the retainer never deletes a
 *           session a live claim names (below this model's grain: sessGone
 *           is the environment's verdict, whatever deleted the session);
 *           and a dead-session reap of a claim whose event-wait is still
 *           ACTIVE releases it WITHOUT a strike (the session is gone, so
 *           the claim is not held - nobody can finish it - but losing it
 *           while waiting by design is not a failed attempt):
 *           pkg/board/phantom_reap.go, resume_reconcile.go. PhantomReap
 *           (implementer claims) and ReviewerReap's dead-session leg.
 *           Pinned by NoStrikeForReapWhileWaitingOnEvent (born-red:
 *           NEG_PhantomReapStrikesEventWaiter /
 *           NEG_ReviewerReapStrikesEventWaiter).
 *
 * The 2027-01-01 done-outside-the-board class:
 *
 *   IC-MC   a story whose work had merged outside the board could not be
 *           closed: backlog left only by a claim, and a paused row refused
 *           every forward write (owner report, thread 149). THE FIX: the
 *           MANUAL CLOSE (pkg/board/manual_close.go) - an owner/manager
 *           move to done with a required reason, from backlog or a paused
 *           in-flight row. It is audited (closed: the reason row), so the
 *           Done guard admits it in place of criteria + evidence; it
 *           releases exactly the claim the row holds - nothing on a
 *           backlog row, the story slot of a held implementer claim - and
 *           the dependents read the row as done. The model over-
 *           approximates the in-flight precondition (pause is below its
 *           grain: every in_progress / in_review row is closable) and
 *           checks it on its own config (MC_SprintBoardClose;
 *           ManualCloseEnabled = FALSE elsewhere keeps the other configs'
 *           state spaces unchanged). Pinned by DoneGuard, ClosedIsDone,
 *           BlockedStaysBacklog, SlotCounterTracksClaims and
 *           ManualCloseReleasesOnlyWhatItHolds (born-red:
 *           NEG_ManualCloseReleasesUnheld).
 ***************************************************************************)

EXTENDS Naturals, FiniteSets

CONSTANTS NStories, NWorkers, NCrit, LeaseTime, MaxAttempts, Cooldown,
          WorkerSlots,
          \* --- the 2026-12-27 typed event-wait (IC-EW) -------------------
          MaxWait,          \* EngineConfig.EventWaitMax (default 24h) in ticks
          EventWaitHold,    \* the hold is armed (FALSE = the pre-fix ladder:
                            \* NEG_EventWaitNoHold)
          EventWaitBounded, \* the hold honors MaxWait  (FALSE = an unbounded
                            \* hold: NEG_EventWaitUnbounded)
          \* --- the 2026-12-28 blind memory source (IC-MB) ---------------
          BlindSourceDefers, \* a blind reporter's sample DEFERS admission
                            \* (FALSE = the pre-fix silence: a sample with no
                            \* memory figures read as an open guard -
                            \* NEG_BlindSourceAdmits)
          \* --- the 2026-12-29 refused-verdict class (IC-RV) ------------
          RefusedVerdictNoStrike, \* the reaper ends an ANSWERED reviewer
                            \* claim without a strike (FALSE = the pre-fix
                            \* reaper: NEG_RefusedVerdictStrike)
          \* --- the 2026-12-30 fail-verdict requeue (IC-RV) --------------
          RequeueClaimable, \* the dispatch's candidate set includes the
                            \* re-queued rows (FALSE = a candidate predicate
                            \* that never re-picks them: NEG_RequeueNeverRepicked)
          ReviewRoundCap,   \* EngineConfig.ReviewRoundCap: the fail verdict
                            \* reaching this many rounds lands failed
          \* --- the 2026-12-29 reviewer event-wait class (IC-RW) ----------
          ReviewerEventWaitHold, \* the reviewer reap arms hold an ACTIVE
                            \* reviewer event-wait (FALSE = the reaper takes
                            \* the idle waiting reviewer:
                            \* NEG_ReviewerEventWaitReaped)
          \* --- the 2026-12-30 phantom-reap-of-a-waiter class (IC-PW) ----
          PhantomLossNoStrike,  \* the implementer phantom reap of an
                            \* active-wait claim costs no strike (FALSE =
                            \* the pre-fix reap: NEG_PhantomReapStrikesEventWaiter)
          ReviewerLossNoStrike, \* the reviewer dead-session reap of an
                            \* active-wait claim costs no strike (FALSE =
                            \* the pre-fix reap: NEG_ReviewerReapStrikesEventWaiter)
          \* --- the 2027-01-01 manual close (IC-MC) -----------------------
          ManualCloseEnabled, \* the owner/manager close is in the model
                            \* (FALSE = the pre-fix machine; every config but
                            \* MC_SprintBoardClose and its negative)
          ManualCloseReleasesOnlyHeld \* the close frees a story slot only
                            \* when the row held one (FALSE = the naive copy of
                            \* the in-flight done arm, which frees a slot on
                            \* every close: NEG_ManualCloseReleasesUnheld)

VARIABLES stage, claim, attempts, cooldown, crit, evidence, now, nextToken,
          \* --- the 2026-12-15 slot-gate / resume-reconcile state -------
          slotInUse,   \* live STORY-claim slots in use (the project occupancy
                       \* counter the gate counts against WorkerSlots; reviewer
                       \* claims are fleet members, never slot members - #2339
                       \* deliverable 3)
          suspended,   \* the workspace is suspended (the engine is down)
          suspByHeuristic, \* the suspend was the engine's OWN idle-suspend
                           \* heuristic (the veto's subject - an external/
                           \* user suspend legitimately carries pending work)
          sessGone,    \* the holder session of story s's claim is gone
                       \* (refresh-killed; the 24h lease outlives it)
          \* --- the 2026-12-27 wedge-liveness state ----------------------
          working,     \* the holder session of story s's claim is ACTIVELY
                       \* executing: busy (mid-turn - streaming or an
                       \* in-flight tool call) or a worker-activity frame
                       \* inside the activity window. The platform's session
                       \* signal - NOT the board progress clock.
          \* --- the 2026-12-27 board-backpressure state ------------------
          pressured,   \* the workspace pod is under DEBOUNCED board
                       \* backpressure (pkg/board/pressure_state.go: the
                       \* spawn-admission guard deferring continuously
                       \* past the engine's start dwell). Admission is
                       \* deferred AND the lease clock is frozen while it
                       \* holds (pkg/board/pressure_hold.go).
          \* --- the 2026-12-28 blind memory source state (IC-MB) ---------
          memBlind,    \* the workspace's pressure reporter CANNOT READ the
                       \* workspace's memory (agentd memory_source.go: the
                       \* sidecar's control-socket source down, or no
                       \* cgroup/meminfo) - its samples carry
                       \* mem_source_unavailable. The 0.44.80 canary:
                       \* the sidecar read its OWN cgroup (or pushed
                       \* nothing) and the board admitted unbounded
                       \* spawns into a pod it could not see.
          \* --- the 2026-12-27 typed event-wait state (IC-EW) ------------
          waitUntil,   \* the declared event-wait's deadline (now + MaxWait at
                       \* board_wait{waitOn:event}); 0 = no event-wait. The
                       \* production clock is the wait_declared audit row.
          escalated,   \* the row is parked as an owner question
                       \* (pending_input, origin stuck_turn - the claim
                       \* HELD): the stuck_turn arms and the wait-expired
                       \* terminus. A parked row is not a ladder victim.
          \* --- the 2026-12-29 refused-verdict state (IC-RV) -------------
          failures,    \* the #1813 failure_count (the strikes a reaper
                       \* charges; the persona re-arm stops at the cap)
          answered,    \* the live reviewer claim's verdict was RECORDED but
                       \* its transition REFUSED: "none" | "fail" | "approve"
                       \* (production: the review_verdict event's claimRef =
                       \* the live claim's token hash)
          \* --- the 2026-12-30 fail-verdict requeue state ----------------
          rounds,      \* tasks.review_rounds (fail-verdict review rounds)
          requeuedAt,  \* tasks.requeued_at as an order key: 0 = never
                       \* re-queued (or claimed since); else the requeue's
                       \* clock (nextToken + 1 - monotone; ties break by id,
                       \* candidateSQL's own tie-break)
          \* --- the 2027-01-01 manual close state (IC-MC) -----------------
          closed       \* the row reached done by the MANUAL CLOSE: its
                       \* move_stage audit row (manual_close, the reason)

vars == << stage, claim, attempts, cooldown, crit, evidence, now, nextToken,
          slotInUse, suspended, suspByHeuristic, sessGone, working, pressured,
          memBlind, waitUntil, escalated, failures, answered, rounds, requeuedAt, closed >>
\* The engine's variables (every one but the close's audit): the fairness
\* subscripts - an engine action never writes closed (Next conjoins
\* UNCHANGED closed), and TLC requires a fair action to prime every
\* subscript variable.
engineVars == << stage, claim, attempts, cooldown, crit, evidence, now, nextToken,
                slotInUse, suspended, suspByHeuristic, sessGone, working, pressured,
                memBlind, waitUntil, escalated, failures, answered, rounds, requeuedAt >>

Story == 1..NStories
Worker == 1..NWorkers
Criterion == 1..NCrit
Stage == { "backlog", "in_progress", "in_review", "done", "failed" }

NoClaim == [holder |-> 1, token |-> 0, role |-> "implementer", expiry |-> 0]
Verdicts == {"none", "fail", "approve"}
IsNoClaim(c) == c.token = 0

\* Dependency shape: fan-out (story 1 feeds every other story). The
\* original linear chain (s+1 blocked by s) SERIALIZED claims so totally
\* that at most one claim was ever live - a ready row implied zero live
\* claims, so the slot gate could never bind and the incident shape (two
\* leases holding both slots while a ready row starves) was unreachable.
\* The fan-out admits two simultaneous claims once story 1 is done,
\* which makes the gate LOAD-BEARING (the second mint is refused at
\* WorkerSlots = 1) and the 2026-12-15 wedge reachable. (Checker-forced
\* finding - see README.md.)
Deps == [s \in Story |-> IF s = 1 THEN {} ELSE {1}]
Blocked(s) == \E d \in Deps[s] : stage[d] # "done" /\ stage[s] # "done"

Ready(s) == /\ stage[s] = "backlog"
             /\ ~Blocked(s)
             /\ cooldown[s] \leq now
             /\ IsNoClaim(claim[s])

\* THE DISPATCH CANDIDATE SET (candidateSQL): the ready rows - with
\* RequeueClaimable = FALSE (NEG_RequeueNeverRepicked) a buggy predicate
\* that skips the re-queued rows.
Requeued(s)  == requeuedAt[s] # 0
Candidate(s) == Ready(s) /\ (RequeueClaimable \/ ~Requeued(s))
\* candidateSQL's ORDER BY: (requeued_at IS NULL), requeued_at, id.
OrderedBefore(x, y) ==
    \/ Requeued(x) /\ ~Requeued(y)
    \/ Requeued(x) /\ Requeued(y) /\ (requeuedAt[x] < requeuedAt[y] \/ (requeuedAt[x] = requeuedAt[y] /\ x < y))
    \/ ~Requeued(x) /\ ~Requeued(y) /\ x < y
\* A re-queued row waiting in backlog (the liveness subject).
RequeueWaiting(s) == stage[s] = "backlog" /\ Requeued(s)
\* A seat the dispatch can mint into now.
\* (IC-MB: a blind memory source defers the mint like backpressure -
\* AdmissionGated's two causes, inlined: it is defined below - so a
\* blind instant is not an open seat.)
SeatOpen == slotInUse < WorkerSlots /\ ~suspended /\ ~pressured /\ ~(BlindSourceDefers /\ memBlind)

\* A bounced row the dispatch can re-claim NOW (Reclaim's guards minus
\* the slot gate) - the re-claim half of the dispatchable surface.
Reclaimable(s) == /\ stage[s] = "in_progress"
                  /\ IsNoClaim(claim[s])
                  /\ ~Blocked(s)
                  /\ cooldown[s] \leq now

\* Any non-terminal row - the suspend veto's subject (a row that still
\* needs the engine; "pending work" in the board-state sense).
PendingRows == \E s \in Story : stage[s] \in {"backlog", "in_progress", "in_review"}

\* The dispatchable surface: a row the dispatch can mint on NOW.
Dispatchable(s) == Ready(s) \/ Reclaimable(s)
DispatchableWork == \E s \in Story : Dispatchable(s)

\* A dead lease: the claim record (and its slot) is live while the
\* holder session is gone (the refresh-killed class - the lease outlives
\* the session, the Tick sweep is expiry-based and does not observe it).
DeadLease(s) == ~IsNoClaim(claim[s]) /\ sessGone[s]

\* Slots usable once the resume-time reconcile has reaped the dead
\* leases: free now, or held by a lease the reconcile will reap.
SlotsUsableAfterReap == slotInUse < WorkerSlots \/ \E s \in Story : DeadLease(s)

\* A live claim whose holder session is ALIVE - a fresh mint (every mint
\* births a session; RefreshKill marks the dead ones). The observable of
\* "the dispatcher minted a claim": true at a state where it was false
\* implies a mint happened in between.
LiveFreshClaim == \E s \in Story : ~IsNoClaim(claim[s]) /\ ~sessGone[s]

\* --- the typed event-wait (IC-EW, pkg/board/event_wait_hold.go) ---------
\* A declared event-wait; ACTIVE (the requirement's truth) while its
\* deadline is in the future; EXPIRED once the deadline passed.
WaitDeclared(s) == waitUntil[s] > 0
WaitActive(s)   == waitUntil[s] > now
WaitExpired(s)  == WaitDeclared(s) /\ ~WaitActive(s)
\* What the hold SHELTERS (the implementation under check): the active
\* waits - or, with the bound dropped (NEG_EventWaitUnbounded), every
\* declared wait; nothing at all with the hold disarmed (NEG_EventWaitNoHold).
Sheltered(s) == /\ EventWaitHold
                /\ IF EventWaitBounded THEN WaitActive(s) ELSE WaitDeclared(s)
\* IC-RW: what the REVIEWER's lease sweep shelters - the in_review hold
\* (rc1PersonaClaims' holdReviewerEventWait) keeps the active wait; the
\* reap arms' hold is ReviewerReap's own guard. Its own knob, so the
\* implementer ladder's negatives stay specific to the ladder.
ReviewerWaitHeld(s) == /\ ReviewerEventWaitHold
                       /\ IF EventWaitBounded THEN WaitActive(s) ELSE WaitDeclared(s)
\* The lease sweep's hold, per claim role.
WaitHeld(s) == IF claim[s].role = "reviewer" THEN ReviewerWaitHeld(s) ELSE Sheltered(s)

\* --- spawn admission (pkg/board/admission.go admissionDeferred) ----------
\* Every claim mint is gated on the admission verdict: the debounced
\* backpressure state (2026-12-27) OR - 2026-12-28 - a BLIND memory source
\* (sampleAdmissionVerdict: PressureSample.MemoryDeferred() folds
\* mem_source_unavailable in; the raw verdict, no debounce). With
\* BlindSourceDefers = FALSE the blind sample reads open - the pre-fix
\* shape NEG_BlindSourceAdmits pins.
AdmissionGated == pressured \/ (BlindSourceDefers /\ memBlind)

-----------------------------------------------------------------------------

Init == /\ stage      = [s \in Story |-> "backlog"]
        /\ claim      = [s \in Story |-> NoClaim]
        /\ attempts   = [s \in Story |-> 0]
        /\ cooldown   = [s \in Story |-> 0]
        /\ crit       = [s \in Story |-> [c \in Criterion |-> FALSE]]
        /\ evidence   = [s \in Story |-> FALSE]
        /\ now        = 0
        /\ nextToken  = 0
        /\ slotInUse  = 0
        /\ suspended  = FALSE
        /\ suspByHeuristic = FALSE
        /\ sessGone   = [s \in Story |-> FALSE]
        /\ working    = [s \in Story |-> FALSE]
        /\ pressured  = FALSE
        /\ memBlind   = FALSE
        /\ waitUntil  = [s \in Story |-> 0]
        /\ escalated  = [s \in Story |-> FALSE]
        /\ failures   = [s \in Story |-> 0]
        /\ answered   = [s \in Story |-> "none"]
        /\ rounds     = [s \in Story |-> 0]
        /\ requeuedAt = [s \in Story |-> 0]
        /\ closed     = [s \in Story |-> FALSE]

\* The engine claims the FIRST candidate in candidateSQL's order (the
\* re-queued rows ahead of never-started backlog, FIFO among them by
\* requeued_at; then creation order) and assigns a worker.
\* THE SLOT GATE (IC-SG1): the mint is refused when the slots are full -
\* in_use < WorkerSlots is the hard gate at EVERY claim mint (a re-queued
\* row included: no exemption), and the mint consumes one slot. A
\* re-queued row's claim consumes NO attempt (claim_incremented_attempts
\* = false - the review round is attempts-neutral; the review-round cap
\* bounds the loop) and clears requeued_at. The engine is down while
\* suspended (the pod is deleted): every engine action is gated on
\* ~suspended.
EngineClaim == /\ ~suspended
               /\ ~AdmissionGated   \* admission deferral: no mint under backpressure (2026-12-27) or blind (2026-12-28)
               /\ \E w \in Worker :
                    LET cands == {s \in Story : Candidate(s)}
                    IN /\ cands # {}
                       /\ slotInUse < WorkerSlots
                       /\ LET s == CHOOSE x \in cands : \A y \in cands \ {x} : OrderedBefore(x, y)
                          IN /\ stage'    = [stage EXCEPT ![s] = "in_progress"]
                             /\ claim'    = [claim EXCEPT ![s] = [holder |-> w,
                                                                  token  |-> nextToken + 1,
                                                                  role   |-> "implementer",
                                                                  expiry |-> now + LeaseTime]]
                             /\ attempts' = [attempts EXCEPT ![s] = IF Requeued(s) THEN @ ELSE @ + 1]
                             /\ requeuedAt' = [requeuedAt EXCEPT ![s] = 0]
                             /\ nextToken' = nextToken + 1
                             /\ slotInUse' = slotInUse + 1
                             /\ sessGone' = [sessGone EXCEPT ![s] = FALSE]
                             /\ working' = [working EXCEPT ![s] = FALSE]
                             /\ UNCHANGED << pressured, memBlind, crit, evidence, cooldown, now,
                                             suspended, suspByHeuristic, waitUntil, escalated, failures, answered, rounds >>

\* A dead holder session cannot act: the lease persists but the SESSION
\* is gone (the refresh-killed class). The work actions are gated on
\* ~sessGone - the wedge rows sit frozen until the lease is reaped.
Heartbeat(s, w) == /\ ~suspended
                   /\ ~sessGone[s]
                   /\ ~IsNoClaim(claim[s])
                   /\ claim[s].holder = w
                   /\ claim[s].role = "implementer"
                   /\ claim' = [claim EXCEPT ![s] = [@ EXCEPT !.expiry = now + LeaseTime]]
                   /\ UNCHANGED << pressured, memBlind, stage, attempts, cooldown, crit, evidence, now, nextToken,
                                   slotInUse, sessGone, suspended, suspByHeuristic, working,
                                   waitUntil, escalated, failures, answered, rounds, requeuedAt >>

\* in_progress -> in_review: the worker's claim is consumed; the row re-arms
\* (NoClaim) for the reviewer's claim. The implementer's slot is released.
ToReview(s, w) == /\ ~suspended
                  /\ ~sessGone[s]
                  /\ stage[s] = "in_progress"
                  /\ ~IsNoClaim(claim[s])
                  /\ claim[s].holder = w
                  /\ claim[s].role = "implementer"
                  /\ stage' = [stage EXCEPT ![s] = "in_review"]
                  /\ claim' = [claim EXCEPT ![s] = NoClaim]
                  /\ slotInUse' = slotInUse - 1
                  /\ sessGone' = [sessGone EXCEPT ![s] = FALSE]
                  /\ working' = [working EXCEPT ![s] = FALSE]
                  \* any worker-anchored advance clears the wait (stage.go)
                  /\ waitUntil' = [waitUntil EXCEPT ![s] = 0]
                  /\ escalated' = [escalated EXCEPT ![s] = FALSE]
                  \* #1813 reset_overlay: a completed turn clears the failure count
                  /\ failures' = [failures EXCEPT ![s] = 0]
                  /\ UNCHANGED << pressured, memBlind, attempts, cooldown, crit, evidence, now, nextToken,
                                  suspended, suspByHeuristic, answered, rounds, requeuedAt >>

\* The reviewer claim mints a session too - but it is NOT a slot member
\* (#2339 deliverable 3, decided): worker_slots dials STORY-worker
\* concurrency; a reviewer claim rides the row's lifecycle tail (the
\* implementer's claim ENDED at review entry) and consumes WORKSPACE
\* fleet capacity, which is out of this per-project model's slot
\* arithmetic (composable - the fleet counter is a different cell).
\* The mint is therefore UNGATED by slotInUse and consumes no slot.
ReviewerClaim(s, w) == /\ ~suspended
                       /\ ~AdmissionGated   \* admission deferral (2026-12-27/28)
                       /\ stage[s] = "in_review"
                       /\ IsNoClaim(claim[s])
                       \* the persona re-arm escalates at the attempts cap
                       \* instead of minting (persona.go) - the strikes bound it
                       /\ failures[s] < MaxAttempts
                       /\ claim' = [claim EXCEPT ![s] = [holder |-> w,
                                                         token  |-> nextToken + 1,
                                                         role   |-> "reviewer",
                                                         expiry |-> now + LeaseTime]]
                       /\ nextToken' = nextToken + 1
                       /\ sessGone' = [sessGone EXCEPT ![s] = FALSE]
                       /\ answered' = [answered EXCEPT ![s] = "none"]
                       /\ UNCHANGED << pressured, memBlind, stage, attempts, cooldown, crit, evidence, now,
                                       slotInUse, suspended, suspByHeuristic, working,
                                       waitUntil, escalated, failures, rounds, requeuedAt >>

\* The reviewer (in_review claimant) checks off a criterion. Workers cannot
\* self-certify (the #1946 ruling): the guard requires the reviewer claim.
CheckCriterion(s, c, w) == /\ ~suspended
                           /\ ~sessGone[s]
                           /\ stage[s] = "in_review"
                           /\ ~IsNoClaim(claim[s])
                           /\ claim[s].holder = w
                           /\ claim[s].role = "reviewer"
                           /\ crit' = [crit EXCEPT ![s] = [@ EXCEPT ![c] = TRUE]]
                           /\ UNCHANGED << pressured, memBlind, stage, claim, attempts, cooldown, evidence, now, nextToken,
                                           slotInUse, sessGone, suspended, suspByHeuristic, working,
                                           waitUntil, escalated, failures, answered, rounds, requeuedAt >>

AttachEvidence(s, w) == /\ ~suspended
                        /\ ~sessGone[s]
                        /\ stage[s] = "in_review"
                        /\ ~IsNoClaim(claim[s])
                        /\ claim[s].holder = w
                        /\ claim[s].role = "reviewer"
                        /\ evidence' = [evidence EXCEPT ![s] = TRUE]
                        /\ UNCHANGED << pressured, memBlind, stage, claim, attempts, cooldown, crit, now, nextToken,
                                        slotInUse, sessGone, suspended, suspByHeuristic, working,
                                        waitUntil, escalated, failures, answered, rounds, requeuedAt >>

\* Approve: the Done guard - ALL criteria met AND evidence, else refusal.
\* The claim being cleared is the REVIEWER's - it holds no project slot
\* (fleet member, #2339 deliverable 3), so no slot arithmetic here.
Approve(s, w) == /\ ~suspended
                 /\ ~sessGone[s]
                 /\ stage[s] = "in_review"
                 /\ ~IsNoClaim(claim[s])
                 /\ claim[s].holder = w
                 /\ claim[s].role = "reviewer"
                 /\ \A c \in Criterion : crit[s][c]
                 /\ evidence[s]
                 /\ stage' = [stage EXCEPT ![s] = "done"]
                 /\ claim' = [claim EXCEPT ![s] = NoClaim]
                 /\ sessGone' = [sessGone EXCEPT ![s] = FALSE]
                 /\ failures' = [failures EXCEPT ![s] = 0]
                 /\ answered' = [answered EXCEPT ![s] = "none"]
                 \* IC-RW: the verdict clears the reviewer's wait (verdict.go)
                 /\ waitUntil' = [waitUntil EXCEPT ![s] = 0]
                 /\ UNCHANGED << pressured, memBlind, attempts, cooldown, crit, evidence, now, nextToken,
                                 slotInUse, suspended, suspByHeuristic, working,
                                 escalated, rounds, requeuedAt >>

\* IC-RV (the approve twin, tsk-wooden-nutmeg-stencils): an approve the
\* Done guard REFUSES (a criterion unchecked, or no evidence) is a
\* RECORDED outcome (applied=false): the row stays in_review, the
\* reviewer claim stays live, and the claim is marked ANSWERED. The
\* reviewer may still act on the refusal's next step (CheckCriterion /
\* AttachEvidence, then Approve) while its claim lives.
ApproveRefused(s, w) == /\ ~suspended
                        /\ ~sessGone[s]
                        /\ stage[s] = "in_review"
                        /\ ~IsNoClaim(claim[s])
                        /\ claim[s].holder = w
                        /\ claim[s].role = "reviewer"
                        /\ answered[s] = "none"
                        /\ ~(/\ \A c \in Criterion : crit[s][c]
                             /\ evidence[s])
                        /\ answered' = [answered EXCEPT ![s] = "approve"]
                        \* IC-RW: a REFUSED verdict clears the wait too (clearVerdictWaitTx)
                        /\ waitUntil' = [waitUntil EXCEPT ![s] = 0]
                        /\ UNCHANGED << pressured, memBlind, stage, claim, attempts, cooldown, crit, evidence, now,
                                        nextToken, slotInUse, sessGone, suspended, suspByHeuristic,
                                        working, escalated, failures, rounds, requeuedAt >>

\* The re-claim: an in_progress story whose claim was dropped (a lapse
\* swept by Tick, a dead lease reaped by Resume; a fail verdict never
\* lands here - it re-queues to backlog, FailRequeue) re-enters the pool through the
\* engine, gated by the same
\* predicates a backlog claim checks (dependencies still done, cooldown
\* passed) - and the re-claim CONSUMES AN ATTEMPT, same as the first
\* claim: attempts is the claim counter (the review loop is bounded
\* separately, by the review-round cap - RoundCapTerminus). The re-claim is ALSO a mint:
\* the slot gate applies and a slot is consumed.
Reclaim(s, w) == /\ ~suspended
               /\ ~AdmissionGated   \* admission deferral (2026-12-27/28)
               /\ slotInUse < WorkerSlots
               /\ stage[s] = "in_progress"
               /\ IsNoClaim(claim[s])
               /\ ~Blocked(s)
               /\ cooldown[s] \leq now
               /\ claim' = [claim EXCEPT ![s] = [holder |-> w,
                                                 token  |-> nextToken + 1,
                                                 role   |-> "implementer",
                                                 expiry |-> now + LeaseTime]]
               /\ attempts' = [attempts EXCEPT ![s] = @ + 1]
               /\ nextToken' = nextToken + 1
               /\ slotInUse' = slotInUse + 1
               /\ sessGone' = [sessGone EXCEPT ![s] = FALSE]
               /\ working' = [working EXCEPT ![s] = FALSE]
               /\ UNCHANGED << pressured, memBlind, stage, cooldown, crit, evidence, now,
                               suspended, suspByHeuristic, waitUntil, escalated, failures, answered, rounds, requeuedAt >>

\* Fail: findings embedded (the verdict chain the next charter leads
\* with). The cleared reviewer claim holds no project slot (fleet member,
\* #2339 deliverable 3).
ReviewerFailing(s, w) == /\ ~suspended
                         /\ ~sessGone[s]
                         /\ stage[s] = "in_review"
                         /\ ~IsNoClaim(claim[s])
                         /\ claim[s].holder = w
                         /\ claim[s].role = "reviewer"
                         /\ answered[s] = "none"

\* THE REVIEW-ROUND CAP (requeue.go): the fail verdict that brings the
\* story's review rounds to ReviewRoundCap lands it FAILED (escalated - a
\* human decides) instead of re-queuing; cooldown + Rearm as for every
\* failure terminus. No strike: a review round is not an attempt failure.
RoundCapTerminus(s, w) == /\ ReviewerFailing(s, w)
                          /\ rounds[s] + 1 \geq ReviewRoundCap
                          /\ stage'    = [stage EXCEPT ![s] = "failed"]
                          /\ cooldown' = [cooldown EXCEPT ![s] = now + Cooldown]
                          /\ claim'    = [claim EXCEPT ![s] = NoClaim]
                          /\ sessGone' = [sessGone EXCEPT ![s] = FALSE]
                          /\ answered' = [answered EXCEPT ![s] = "none"]
                          /\ rounds'   = [rounds EXCEPT ![s] = @ + 1]
                          /\ waitUntil' = [waitUntil EXCEPT ![s] = 0]
                          /\ UNCHANGED << pressured, memBlind, attempts, crit, evidence, now, nextToken,
                                          slotInUse, suspended, suspByHeuristic, working,
                                          escalated, failures, requeuedAt >>

\* THE REQUEUE (owner decision 2026-12-30, requeue.go verdictRequeueTx):
\* the fail verdict ends the reviewer claim and moves the story
\* in_review -> backlog in the verdict's own transaction. NOTHING is
\* minted - no slot consumed, nothing to gate or exempt (the #2720
\* slot-gate-exempt bounce, FailBounce, is gone, and with it every
\* overshoot). No strike, no attempt. The row carries its requeue key
\* (requeued_at) and the dispatch picks it ahead of never-started backlog
\* when a seat frees (EngineClaim).
FailRequeue(s, w) == /\ ReviewerFailing(s, w)
                     /\ rounds[s] + 1 < ReviewRoundCap
                     /\ stage'      = [stage EXCEPT ![s] = "backlog"]
                     /\ claim'      = [claim EXCEPT ![s] = NoClaim]
                     /\ sessGone'   = [sessGone EXCEPT ![s] = FALSE]
                     /\ answered'   = [answered EXCEPT ![s] = "none"]
                     /\ rounds'     = [rounds EXCEPT ![s] = @ + 1]
                     /\ requeuedAt' = [requeuedAt EXCEPT ![s] = nextToken + 1]
                     /\ waitUntil'  = [waitUntil EXCEPT ![s] = 0]
                     /\ UNCHANGED << pressured, memBlind, attempts, cooldown, crit, evidence, now, nextToken,
                                     slotInUse, suspended, suspByHeuristic, working,
                                     escalated, failures >>

\* THE STALE-LEASE REAPER on a reviewer claim (resume_reconcile.go, the
\* phantom reap, the persona lapse): a reviewer whose session shows no
\* live process - dead (sessGone), or idle after its verdict was
\* recorded (answered: the incident's shape - its job is done) - has its
\* claim reaped; the persona re-arm mints the next reviewer. A reap is a
\* #1813 strike - EXCEPT, with the fix (RefusedVerdictNoStrike), when
\* the claim already ANSWERED: the claim ends without a failure
\* increment (verdict_refusal.go). No new work was produced either way:
\* the row stays in_review.
\* IC-RW (tsk-tonal-sitar-generates): a reviewer that DECLARED an
\* event-wait idles by design - no live process, the chain check's own
\* "stale lease" premise - so without the hold (ReviewerEventWaitHold =
\* FALSE, the incident) the reaper takes it. With the hold the chain
\* check keeps a waiting reviewer whose session lives (resume_reconcile.go's
\* stage-agnostic predicate); a dead session is reaped whether or not it
\* waits; the bound is the lease sweep's (Tick releases an expired wait).
\* IC-PW (2026-12-30, tsk-thematic-cathedral-squeals): the dead-session
\* reap of a reviewer whose wait is still ACTIVE costs no strike
\* (ReviewerLossNoStrike) - the session was lost while waiting by design
\* (the incident: the worker retainer deleted it mid-CI-wait).
ReviewerReap(s) == /\ ~suspended
                   /\ ~pressured   \* the backpressure hold freezes reviewer claims too
                   /\ stage[s] = "in_review"
                   /\ ~IsNoClaim(claim[s])
                   /\ claim[s].role = "reviewer"
                   /\ \/ sessGone[s]
                      \/ answered[s] # "none"
                      \/ WaitDeclared(s) /\ ~ReviewerEventWaitHold
                   /\ claim'    = [claim EXCEPT ![s] = NoClaim]
                   /\ sessGone' = [sessGone EXCEPT ![s] = FALSE]
                   /\ failures' = [failures EXCEPT ![s] =
                                      IF \/ RefusedVerdictNoStrike /\ answered[s] # "none"
                                         \/ ReviewerLossNoStrike /\ sessGone[s] /\ WaitActive(s)
                                      THEN @ ELSE @ + 1]
                   /\ answered' = [answered EXCEPT ![s] = "none"]
                   /\ waitUntil' = [waitUntil EXCEPT ![s] = 0]
                   /\ UNCHANGED << pressured, memBlind, stage, attempts, cooldown, crit, evidence, now,
                                   nextToken, slotInUse, suspended, suspByHeuristic, working,
                                   escalated, rounds, requeuedAt >>

\* The rearm: failed -> backlog once the cooldown set at the failure
\* terminus has passed (the cooldown is LOAD-BEARING: Fail writes it,
\* Rearm honors it, Tick advances the clock past it), attempts reset
\* (the fresh-judgment ledger).
Rearm(s) == /\ ~suspended
            /\ stage[s] = "failed"
            /\ cooldown[s] \leq now
            /\ stage'    = [stage EXCEPT ![s] = "backlog"]
            /\ attempts' = [attempts EXCEPT ![s] = 0]
            /\ cooldown' = [cooldown EXCEPT ![s] = 0]
            /\ failures' = [failures EXCEPT ![s] = 0]
            /\ rounds'   = [rounds EXCEPT ![s] = 0]
            /\ requeuedAt' = [requeuedAt EXCEPT ![s] = 0]
            /\ UNCHANGED << pressured, memBlind, claim, crit, evidence, now, nextToken,
                            slotInUse, sessGone, suspended, suspByHeuristic, working,
                            waitUntil, escalated, answered >>

\* The clock tick IS the lease-ladder sweep: every claim whose expiry has
\* passed is cleared atomically (the supervisor's periodic poll semantics -
\* a lapsed claim never survives past the sweep that observes it). The
\* sweep is EXPIRY-based: it does not observe the refresh-killed class (a
\* 24h lease outlives the observation window) - that is the resume-time
\* reconcile's job (Resume below). Each swept STORY claim releases its
\* slot (a swept reviewer claim releases none - fleet member).
\* (Historical note: an explicit LeaseLapse action was removed - it
\* fired 0:0 in every profile because the Tick sweep is ATOMIC and
\* strictly stronger: the state "a lapsed claim observable" never
\* survives past the Tick that advances the clock. The README's
\* finding #2 records the design: the clock tick IS the lease-ladder
\* sweep, not an adjunct to it.)
\*
\* THE ACTIVE-SESSION DEFERRAL (2026-12-27): a lapsed claim whose holder
\* session is WORKING (busy, or a worker-activity frame inside the
\* window - pkg/board/session_activity.go) is NOT cleared: the sweep
\* renews it in place (the defer write; production bounds the hold by
\* the busy cap and then parks the row for the owner - stuck_turn,
\* claim HELD - never a clear). The board progress clock is not
\* consulted: a worker mid-tool-call for 100 minutes is alive.
\*
\* THE PRESSURE FREEZE (2026-12-27, pkg/board/pressure_hold.go): while the
\* workspace is under debounced backpressure the sweep does NOT clear a
\* lapsed claim either - it renews it in place (source=backpressure). A
\* worker starved of CPU/memory by its own pod cannot answer the ladder
\* in time; starvation is never read as a lapse or a wedge. Once the
\* pressure clears the clock ages normally again (PressureAgingResumes).
\* (Production also excludes the pressured interval from the
\* heartbeat-lapse arm's progress-clock age and bounds one hold episode
\* by PressureHoldMax - finite-trace refinements the model's 3-tick
\* horizon collapses.)
\*
\* THE EVENT-WAIT HOLD (2026-12-27, pkg/board/event_wait_hold.go): a
\* lapsed claim whose row carries an ACTIVE typed event-wait is renewed
\* in place too (source=event_wait) - a worker that declared what it is
\* waiting on is not lapsed. An ESCALATED row (an owner question,
\* pending_input) is not a sweep victim at all; the model renews its
\* lease (the frozen row holds its claim for the owner's call). IC-RW:
\* a REVIEWER's active wait is held the same way (the persona lapse
\* pass's holdReviewerEventWait); past the bound the sweep releases it.
Lapsed(s) == ~IsNoClaim(claim[s]) /\ claim[s].expiry < now + 1
Cleared(s) == Lapsed(s) /\ ~working[s] /\ ~pressured /\ ~escalated[s] /\ ~WaitHeld(s)
Tick == /\ ~suspended
        /\ now' = now + 1
        /\ claim' = [s \in Story |-> IF Cleared(s) THEN NoClaim
                                    ELSE IF Lapsed(s)
                                         THEN [claim[s] EXCEPT !.expiry = now + 1 + LeaseTime]
                                         ELSE claim[s]]
        /\ slotInUse' = slotInUse
                        - Cardinality({s \in Story : Cleared(s) /\ claim[s].role = "implementer"})
        /\ sessGone' = [s \in Story |-> IF Cleared(s) THEN FALSE ELSE sessGone[s]]
        /\ working'  = [s \in Story |-> IF Cleared(s) THEN FALSE ELSE working[s]]
        /\ waitUntil' = [s \in Story |-> IF Cleared(s) THEN 0 ELSE waitUntil[s]]
        \* a cleared claim's answered mark dies with it (the claimRef is token-bound)
        /\ answered' = [s \in Story |-> IF Cleared(s) THEN "none" ELSE answered[s]]
        /\ UNCHANGED << pressured, memBlind, stage, attempts, cooldown, crit, evidence, nextToken,
                        suspended, suspByHeuristic, escalated, failures, rounds, requeuedAt >>

\* --- the 2026-12-15 machinery: kill / suspend / resume-reconcile ---------

\* The environment: the harness refresh kills the holder sessions of the
\* live claims WHOLESALE (the 2026-12-15 refresh event). The claims - the
\* 24h leases - SURVIVE the kill: the lease outlives the session, the
\* slot stays counted, the expiry sweep does not observe it. This is the
\* wedge's premise. (Partial kills are out of scope: the incident's
\* refresh was wholesale.)
RefreshKill == /\ \E s \in Story : ~IsNoClaim(claim[s]) /\ ~sessGone[s]
               /\ sessGone' = [s \in Story |-> IF ~IsNoClaim(claim[s])
                                              THEN TRUE ELSE sessGone[s]]
               \* a dead session emits nothing: it is not working
               /\ working' = [s \in Story |-> IF ~IsNoClaim(claim[s])
                                             THEN FALSE ELSE working[s]]
               /\ UNCHANGED << pressured, memBlind, stage, claim, attempts, cooldown, crit, evidence, now, nextToken,
                               slotInUse, suspended, suspByHeuristic, waitUntil, escalated, failures, answered, rounds, requeuedAt >>

\* The idle-suspend heuristic - WITH THE BOARD-STATE VETO (IC-SG3). The
\* 2026-12-15 incident: the starvation induced a zero-claim idleness and
\* the heuristic suspended a workspace with pending work. The fix gates
\* the heuristic on the board state: it never fires while a non-terminal
\* row exists. (The external/user suspend below is a DIFFERENT path: a
\* deliberate lifecycle op that legitimately carries pending work - the
\* veto is the heuristic's discipline, not the platform's.)
SuspendIdle == /\ ~suspended
               /\ ~PendingRows
               /\ suspended' = TRUE
               /\ suspByHeuristic' = TRUE
               /\ pressured' = FALSE   \* the pod is gone: its sample goes stale (silence heals)
               /\ memBlind' = FALSE    \* likewise (the engine is down; no mint either way)
               /\ UNCHANGED << stage, claim, attempts, cooldown, crit, evidence, now, nextToken,
                               slotInUse, sessGone, working, waitUntil, escalated, failures, answered, rounds, requeuedAt >>

\* The external suspend (user pause, maintenance, node drain): legitimate
\* with pending work - this is the path that makes the resume-time
\* reconcile REACHABLE with a backlog (the veto'd heuristic can no longer
\* produce a suspend-with-backlog state, so the wedge escapes only
\* through a deliberate suspend/resume cycle - exactly the production
\* shape, where workspaces are suspended for many non-board reasons).
SuspendExternal == /\ ~suspended
                   /\ suspended' = TRUE
                   /\ suspByHeuristic' = FALSE
                   /\ pressured' = FALSE   \* the pod is gone: its sample goes stale (silence heals)
                   /\ memBlind' = FALSE    \* likewise (the engine is down; no mint either way)
                   /\ UNCHANGED << stage, claim, attempts, cooldown, crit, evidence, now, nextToken,
                                   slotInUse, sessGone, working, waitUntil, escalated, failures, answered, rounds, requeuedAt >>

\* THE RESUME-TIME LEASE RECONCILE (IC-SG2): reaps every lease whose
\* holder session is gone BEFORE the dispatch resumes - the reap and the
\* unsuspend are ONE atomic step, so no post-resume state exists where
\* the dispatch is awake and a pre-suspend dead lease still holds a
\* slot. IDEALIZATION NOTE (production truth): the phantom reap runs on
\* SWEEP CADENCE - "the phantom reaps on the first sweep after resume"
\* (pkg/board/phantom_reap.go) - and the drive re-enters the scan after
\* resume (pkg/board/reconciler.go); the model collapses the sweep delay
\* into the resume instant, and the slot gate (IC-SG1) covers the
\* interim a real deployment waits through: while a dead lease holds a
\* slot, the dispatch refuses to mint - the starvation cannot WORSEN,
\* and the first sweep converges it. The proven class: the wedge is
\* unrecoverable ONLY if nothing ever reaps; the gate + the reap
\* together exclude that.
\* Only STORY-claim slots are released by the reap (a dead reviewer
\* lease is reaped too - its claim record dies - but it holds no
\* project slot).
\* The engine is down while suspended: nothing else moves; the frozen
\* board rides through the suspension unchanged.
Resume == /\ suspended
          /\ LET reaped == {s \in Story : DeadLease(s)}
             IN /\ claim' = [s \in Story |-> IF s \in reaped THEN NoClaim ELSE claim[s]]
                /\ slotInUse' = slotInUse
                                - Cardinality({s \in reaped : claim[s].role = "implementer"})
                /\ sessGone' = [s \in Story |-> IF s \in reaped THEN FALSE ELSE sessGone[s]]
                /\ suspended' = FALSE
                /\ suspByHeuristic' = FALSE
                \* a reaped claim's wait and owner question die with it (resume_reconcile.go)
                \* SCOPE NOTE (2026-12-29, #2699): production's chain check now
                \* HOLDS an event-waiting claim whose session still exists in the
                \* session index (no process runs during an event-wait; the wake
                \* resumes the session). This model does not distinguish "process
                \* gone" from "session deleted" (one sessGone bit), so Resume still
                \* reaps every DeadLease; the hold is covered by the PG pins
                \* TestResumeReconcile_ActiveEventWaitHoldsClaim / _EventWaitDeadHolder,
                \* not by TLC. Splitting sessGone into the two facts is the follow-up.
                \* The wake's dead-subscriber release (dead_subscriber.go: a provable
                \* wake 404 / index miss clears the hold so the next Resume reaps) is
                \* likewise unmodeled until the split; pinned by
                \* TestDropDeadSubscriber_ReleasesEventWaitThenChainCheckReaps and
                \* TestIntegrationBoardWakeDeadSubscriberReleasesEventWait.
                /\ waitUntil' = [s \in Story |-> IF s \in reaped THEN 0 ELSE waitUntil[s]]
                /\ escalated' = [s \in Story |-> IF s \in reaped THEN FALSE ELSE escalated[s]]
                /\ answered' = [s \in Story |-> IF s \in reaped THEN "none" ELSE answered[s]]
                /\ UNCHANGED << pressured, memBlind, stage, attempts, cooldown, crit, evidence, now, nextToken,
                                working, failures, rounds, requeuedAt >>

\* --- the 2026-12-27 machinery: session activity / the wedge verdict -----

\* The environment: the holder session's ACTIVITY flips (a turn starts or
\* settles; a tool call runs; frames stream). Only a LIVE session on a
\* live implementer claim can be working - a dead (sessGone) session
\* emits nothing.
WorkerActivity(s) == /\ ~suspended
                     /\ ~sessGone[s]
                     /\ stage[s] = "in_progress"
                     /\ ~IsNoClaim(claim[s])
                     /\ claim[s].role = "implementer"
                     /\ working' = [working EXCEPT ![s] = ~@]
                     /\ UNCHANGED << pressured, memBlind, stage, claim, attempts, cooldown, crit, evidence, now,
                                     nextToken, slotInUse, sessGone, suspended, suspByHeuristic,
                                     waitUntil, escalated, failures, answered, rounds, requeuedAt >>

\* THE WEDGE VERDICT (pkg/board/reconciler.go ladderWedge; the 2026-12-27
\* incident): a lease-due implementer claim whose holder session is NOT
\* working (idle, no tool progress, or dead) and never answered the
\* sentinel is failed outright - the claim, its slot, and the session
\* die with it. The production nudge/measure-window rung is collapsed
\* into the guard (an unanswered sentinel is the wedge's premise). THE
\* FIX: ~working[s]. The pre-fix guard keyed on the board progress
\* clock (last_progress_at stale past HeartbeatLapseThreshold), which
\* says nothing about whether the session is executing - the model
\* drops it entirely: progress staleness is not a wedge input.
Wedge(s) == /\ ~suspended
            /\ stage[s] = "in_progress"
            /\ ~IsNoClaim(claim[s])
            /\ claim[s].role = "implementer"
            /\ claim[s].expiry \leq now
            /\ ~working[s]
            /\ ~pressured   \* the backpressure hold: a held victim never reaches the ladder
            /\ ~escalated[s] \* an owner question is not a ladder victim
            /\ ~Sheltered(s) \* the event-wait hold: a held victim never reaches the ladder
            /\ stage'     = [stage EXCEPT ![s] = "failed"]
            /\ claim'     = [claim EXCEPT ![s] = NoClaim]
            /\ cooldown'  = [cooldown EXCEPT ![s] = now + Cooldown]
            /\ slotInUse' = slotInUse - 1
            /\ sessGone'  = [sessGone EXCEPT ![s] = FALSE]
            /\ working'   = [working EXCEPT ![s] = FALSE]
            /\ waitUntil' = [waitUntil EXCEPT ![s] = 0]
            /\ UNCHANGED << pressured, memBlind, attempts, crit, evidence, now, nextToken,
                            suspended, suspByHeuristic, escalated, failures, answered, rounds, requeuedAt >>

\* --- the 2026-12-27 machinery: board backpressure ------------------------

\* The environment: the pod's DEBOUNCED pressure state flips (the engine's
\* start/clear dwell over the reporter's hysteresis latches -
\* pkg/board/pressure_state.go). Only a running (unsuspended) pod reports.
PressureStart == /\ ~suspended
                 /\ ~pressured
                 /\ ~memBlind   \* IC-MB abstraction: the deferral causes alternate (see MemSourceLost)
                 /\ pressured' = TRUE
                 /\ UNCHANGED << memBlind, stage, claim, attempts, cooldown, crit, evidence, now, nextToken,
                                 slotInUse, suspended, suspByHeuristic, sessGone, working,
                                 waitUntil, escalated, failures, answered, rounds, requeuedAt >>
PressureClear == /\ pressured
                 /\ pressured' = FALSE
                 /\ UNCHANGED << memBlind, stage, claim, attempts, cooldown, crit, evidence, now, nextToken,
                                 slotInUse, suspended, suspByHeuristic, sessGone, working,
                                 waitUntil, escalated, failures, answered, rounds, requeuedAt >>

\* --- the 2026-12-28 machinery: the blind memory source (IC-MB) ------------

\* The environment: the reporter loses / regains its memory source (the
\* sidecar's supervisor stops / starts answering the control socket's
\* metrics; the boot window before it listens). Only a running pod
\* reports. ABSTRACTION (state-space budget): blind and pressured are
\* explored as ALTERNATING deferral causes, never overlapping. Both gate
\* admission identically (AdmissionGated), and a blind reporter has no
\* memory figures to latch the pressure on, so the overlap adds no
\* admission behavior - only ~1.7x states and a liveness tableau that
\* blew the lane's 600s per-model guard. It also keeps the flap honest:
\* every blind interval ends in a sighted, unpressured state.
MemSourceLost == /\ ~suspended
                 /\ ~memBlind
                 /\ ~pressured
                 /\ memBlind' = TRUE
                 /\ UNCHANGED << pressured, stage, claim, attempts, cooldown, crit, evidence, now,
                                 nextToken, slotInUse, suspended, suspByHeuristic, sessGone,
                                 working, waitUntil, escalated, failures, answered, rounds, requeuedAt >>
MemSourceRestored == /\ memBlind
                     /\ memBlind' = FALSE
                     /\ UNCHANGED << pressured, stage, claim, attempts, cooldown, crit, evidence,
                                     now, nextToken, slotInUse, suspended, suspByHeuristic,
                                     sessGone, working, waitUntil, escalated, failures, answered, rounds, requeuedAt >>

\* --- the 2026-12-27 machinery: the typed event-wait (IC-EW) ---------------

\* board_wait{waitOn:event} (pkg/board/wait.go declareWaitTx): the claim
\* holder declares ONE event-wait on its live implementer claim; the
\* deadline is the max-wait bound (the condition grammar carries none).
\* A parked (escalated) row CONVERTS: the flag clears, the event-wait
\* takes over (the verb's documented conversion).
\* IC-RW (tsk-tonal-sitar-generates): the REVIEWER's in_review claim may
\* declare one too (waiting on the PR's CI) - before its verdict (the
\* model's scope: production also admits a re-declaration after a
\* refused verdict, which the same hold then covers).
DeclareEventWait(s, w) == /\ ~suspended
                          /\ ~sessGone[s]
                          /\ ~IsNoClaim(claim[s])
                          /\ claim[s].holder = w
                          /\ \/ stage[s] = "in_progress" /\ claim[s].role = "implementer"
                             \/ /\ stage[s] = "in_review" /\ claim[s].role = "reviewer"
                                /\ answered[s] = "none"
                          /\ ~WaitDeclared(s)
                          /\ waitUntil' = [waitUntil EXCEPT ![s] = now + MaxWait]
                          /\ escalated' = [escalated EXCEPT ![s] = FALSE]
                          /\ UNCHANGED << pressured, memBlind, stage, claim, attempts, cooldown, crit, evidence, now,
                                          nextToken, slotInUse, sessGone, suspended, suspByHeuristic,
                                          working, failures, answered, rounds, requeuedAt >>

\* The environment: the declared event fires (the CI goes green / the PR
\* merges) and the wait clears - an exit that counts as advancement (the
\* worker's next stage move, or the wait broker's resolution).
EventFires(s) == /\ WaitDeclared(s)
                 /\ waitUntil' = [waitUntil EXCEPT ![s] = 0]
                 /\ UNCHANGED << pressured, memBlind, stage, claim, attempts, cooldown, crit, evidence, now,
                                 nextToken, slotInUse, sessGone, suspended, suspByHeuristic,
                                 working, escalated, failures, answered, rounds, requeuedAt >>

\* THE STUCK_TURN ESCALATION (ladder_v3.go decideV3's F4 rule + the
\* MidTurnCeiling; session_activity.go's #2554 veto at the busy cap): a
\* lease-due implementer claim whose holder session shows tool ACTIVITY
\* but no board advance is parked as the owner question - the claim
\* HELD. The advance-lapse bound is collapsed into the guard (the model
\* carries no progress clock: any lease-due working row may take it).
\* THE FIX: ~Sheltered(s) - an active event-wait never reaches the arm.
\* The production write converts the wait to the owner's (wait_on='user').
StuckTurn(s) == /\ ~suspended
                /\ stage[s] = "in_progress"
                /\ ~IsNoClaim(claim[s])
                /\ claim[s].role = "implementer"
                /\ claim[s].expiry \leq now
                /\ working[s]
                /\ ~pressured
                /\ ~escalated[s]
                /\ ~Sheltered(s)
                /\ escalated' = [escalated EXCEPT ![s] = TRUE]
                /\ waitUntil' = [waitUntil EXCEPT ![s] = 0]
                /\ UNCHANGED << pressured, memBlind, stage, claim, attempts, cooldown, crit, evidence, now,
                                nextToken, slotInUse, sessGone, suspended, suspByHeuristic, working, failures, answered, rounds, requeuedAt >>

\* THE MAX-WAIT BOUND (event_wait_hold.go): a lease-due row whose
\* event-wait outlived its deadline - and is no longer sheltered - is
\* escalated "wait expired": the owner question, the claim HELD (never a
\* wedge, never a re-pool).
WaitExpire(s) == /\ ~suspended
                 /\ ~pressured   \* the pressure hold runs first
                 /\ stage[s] = "in_progress"
                 /\ ~IsNoClaim(claim[s])
                 /\ claim[s].role = "implementer"
                 /\ claim[s].expiry \leq now
                 /\ WaitExpired(s)
                 /\ ~Sheltered(s)
                 /\ ~escalated[s]
                 /\ escalated' = [escalated EXCEPT ![s] = TRUE]
                 /\ waitUntil' = [waitUntil EXCEPT ![s] = 0]
                 /\ UNCHANGED << pressured, memBlind, stage, claim, attempts, cooldown, crit, evidence, now,
                                 nextToken, slotInUse, sessGone, suspended, suspByHeuristic, working, failures, answered, rounds, requeuedAt >>

\* --- the 2026-12-30 machinery: the phantom reap (IC-PW) -------------------

\* THE PHANTOM REAP (pkg/board/phantom_reap.go): a LIVE (unlapsed) claim
\* whose holder session no longer resolves (sessGone - the session the
\* #1966 retainer deleted, or a refresh-killed ghost) is reaped; the row
\* stays in_progress and re-enters the pool through Reclaim. It skips a
\* frozen workspace and a parked row (pending_input). A dead session is
\* reaped whether or not it waits (nobody can finish the claim). The reap
\* is a #1813 strike - EXCEPT, with the fix (PhantomLossNoStrike), when the
\* claim's event-wait was still ACTIVE: released without a strike (reason
\* session_lost_while_waiting). The reviewer's dead-session reap is
\* ReviewerReap above, under its own knob. The chain check's twin
\* (resume_reconcile.go) is pinned by the PG test
\* TestResumeReconcile_GoneSessionActiveWait_ReleasedWithoutStrike; the
\* model's Resume is the suspend-edge reap (see its scope note).
PhantomReap(s) == /\ ~suspended
                  /\ stage[s] = "in_progress"
                  /\ ~IsNoClaim(claim[s])
                  /\ claim[s].role = "implementer"
                  /\ claim[s].expiry \geq now
                  /\ sessGone[s]
                  /\ ~escalated[s]
                  /\ claim'     = [claim EXCEPT ![s] = NoClaim]
                  /\ slotInUse' = slotInUse - 1
                  /\ sessGone'  = [sessGone EXCEPT ![s] = FALSE]
                  /\ working'   = [working EXCEPT ![s] = FALSE]
                  /\ waitUntil' = [waitUntil EXCEPT ![s] = 0]
                  /\ failures'  = [failures EXCEPT ![s] =
                                       IF PhantomLossNoStrike /\ WaitActive(s) THEN @ ELSE @ + 1]
                  /\ UNCHANGED << pressured, memBlind, stage, attempts, cooldown, crit, evidence, now,
                                  nextToken, suspended, suspByHeuristic, escalated, answered, rounds, requeuedAt >>

\* The owner answers the question (keep going): the flag clears, the
\* claim untouched - the row re-enters the ladder at its next lapse.
OwnerResolve(s) == /\ escalated[s]
                   /\ escalated' = [escalated EXCEPT ![s] = FALSE]
                   /\ UNCHANGED << pressured, memBlind, stage, claim, attempts, cooldown, crit, evidence, now,
                                   nextToken, slotInUse, sessGone, suspended, suspByHeuristic,
                                   working, waitUntil, failures, answered, rounds, requeuedAt >>

\* THE MANUAL CLOSE (IC-MC, pkg/board/manual_close.go): the owner/manager
\* move to done for work that landed outside the board - from backlog, or
\* an in-flight row (production: only a PAUSED one - the model leaves the
\* pause out and over-approximates). Not a worker action (no Worker
\* parameter: production refuses the worker surface and the claim
\* holder's own session); never on an owner-question row (pending_input
\* keeps its own exits). No Done guard: the recorded reason (closed) is
\* the evidence. The row's claim ends; the story slot is freed ONLY when
\* the row held an implementer claim (a backlog row holds none - nothing
\* to release). Dependents read the row as done (Blocked is derived).
ManualClose(s) == /\ ManualCloseEnabled
                  /\ stage[s] \in {"backlog", "in_progress", "in_review"}
                  /\ ~escalated[s]
                  /\ LET held == ~IsNoClaim(claim[s]) /\ claim[s].role = "implementer"
                     IN slotInUse' = IF (held \/ ~ManualCloseReleasesOnlyHeld) /\ slotInUse > 0
                                     THEN slotInUse - 1 ELSE slotInUse
                  /\ stage'      = [stage EXCEPT ![s] = "done"]
                  /\ claim'      = [claim EXCEPT ![s] = NoClaim]
                  /\ sessGone'   = [sessGone EXCEPT ![s] = FALSE]
                  /\ working'    = [working EXCEPT ![s] = FALSE]
                  /\ waitUntil'  = [waitUntil EXCEPT ![s] = 0]
                  /\ answered'   = [answered EXCEPT ![s] = "none"]
                  /\ requeuedAt' = [requeuedAt EXCEPT ![s] = 0]
                  /\ closed'     = [closed EXCEPT ![s] = TRUE]
                  /\ UNCHANGED << pressured, memBlind, attempts, cooldown, crit, evidence, now, nextToken,
                                  suspended, suspByHeuristic, escalated, failures, rounds >>

\* The pre-close machine: no action but ManualClose writes closed.
EngineNext ==
        \/ EngineClaim
        \/ \E s \in Story, w \in Worker : \/ Heartbeat(s, w)
                                         \/ ToReview(s, w)
                                         \/ ReviewerClaim(s, w)
                                         \/ AttachEvidence(s, w)
                                         \/ Approve(s, w)
                                         \/ ApproveRefused(s, w)
                                         \/ RoundCapTerminus(s, w)
                                         \/ FailRequeue(s, w)
                                         \/ Reclaim(s, w)
                                         \/ DeclareEventWait(s, w)
        \/ \E s \in Story, c \in Criterion, w \in Worker :
               CheckCriterion(s, c, w)
        \/ \E s \in Story : Rearm(s)
        \/ \E s \in Story : WorkerActivity(s)
        \/ \E s \in Story : Wedge(s)
        \/ \E s \in Story : ReviewerReap(s)
        \/ \E s \in Story : EventFires(s) \/ StuckTurn(s) \/ WaitExpire(s) \/ OwnerResolve(s)
        \/ \E s \in Story : PhantomReap(s)
        \/ Tick
        \/ RefreshKill
        \/ SuspendIdle
        \/ SuspendExternal
        \/ Resume
        \/ PressureStart
        \/ PressureClear
        \/ MemSourceLost
        \/ MemSourceRestored

Next == \/ EngineNext /\ UNCHANGED closed
        \/ \E s \in Story : ManualClose(s)

\* The story-claim mint surface as 0-arg actions (the ENABLED/fairness
\* forms - defined after the actions they quantify, as TLA+ requires).
\* The mint surface is the STORY-claim mints only: the reviewer mint is
\* not a slot member (#2339 deliverable 3) and does not appear in the
\* slot-gate surface.
TheReclaim == \E s \in Story, w \in Worker : Reclaim(s, w)
TheReviewerClaim == \E s \in Story, w \in Worker : ReviewerClaim(s, w)

-----------------------------------------------------------------------------

TypeOK == /\ stage \in [Story -> Stage]
          /\ attempts \in [Story -> Nat]
          /\ now \in Nat
          /\ nextToken \in Nat
          /\ slotInUse \in Nat
          /\ suspended \in BOOLEAN
          /\ suspByHeuristic \in BOOLEAN
          /\ sessGone \in [Story -> BOOLEAN]
          /\ working \in [Story -> BOOLEAN]
          /\ pressured \in BOOLEAN
          /\ memBlind \in BOOLEAN
          /\ waitUntil \in [Story -> Nat]
          /\ escalated \in [Story -> BOOLEAN]
          /\ failures \in [Story -> Nat]
          /\ answered \in [Story -> Verdicts]
          /\ rounds \in [Story -> 0..ReviewRoundCap]
          /\ requeuedAt \in [Story -> Nat]
          /\ closed \in [Story -> BOOLEAN]

\* At most one live claim per story, and claim tokens are globally unique.
ClaimExclusivity == \A s1, s2 \in Story :
    (claim[s1].token # 0 /\ claim[s2].token # 0) =>
        (s1 = s2 \/ claim[s1].token # claim[s2].token)

\* The Done guard: done implies all criteria met AND evidence - or the
\* audited manual close (IC-MC: the recorded reason stands in for them).
DoneGuard == \A s \in Story :
    stage[s] = "done" => \/ /\ \A c \in Criterion : crit[s][c]
                            /\ evidence[s]
                         \/ closed[s]

\* IC-MC: the close's audit row exists only for a row the close took to
\* done (done is absorbing - nothing re-opens it).
ClosedIsDone == \A s \in Story : closed[s] => stage[s] = "done"

\* Terminal rows hold no claim.
NoClaimWhenDone == \A s \in Story :
    stage[s] \in {"done", "failed", "backlog"} => IsNoClaim(claim[s])

\* A blocked story is never claimed (the ready-set predicate). A done row
\* is never blocked (IC-MC: a manual close may finish a story whose
\* prerequisites are still open - the human's call - and the close clears
\* its is_blocked).
BlockedStaysBacklog == \A s \in Story :
    Blocked(s) => IsNoClaim(claim[s]) /\ stage[s] = "backlog"

\* Live claims hold fresh-or-just-lapsed leases.
LeaseSanity == \A s \in Story :
    ~IsNoClaim(claim[s]) => claim[s].expiry \geq now - 1

\* --- the 2026-12-15 invariants (each maps to its incident class) ---------

\* IC-SG1 (#2339, the slot gate): the story claims never exceed
\* worker_slots - at every state, whatever the claim/clear interleaving.
\* IC-RV (2026-12-30): NO mint is exempt - the fail verdict re-queues
\* instead of minting, so the #2720 overshoot (in_use - verdict_bounces)
\* is gone and the invariant is again over every story claim.
SlotSanity == Cardinality({s \in Story : ~IsNoClaim(claim[s]) /\ claim[s].role = "implementer"})
                  \leq WorkerSlots

\* IC-SG1 (#2339, the slot gate): no STORY-claim MINT fires when the
\* slots are full - at every full state, no story-claim mint action is
\* enabled. The gate in the mint actions is what makes this hold;
\* reverting the gate reddens it (the born-red leg - the model proves
\* the fix, not the wish). The reviewer mint is NOT in the surface: it
\* is a fleet member (#2339 deliverable 3) and legitimately fires when
\* the project slots are full.
NoClaimWhenFull ==
    \/ slotInUse < WorkerSlots
    \/ /\ ~ENABLED EngineClaim
       /\ ~ENABLED TheReclaim

\* IC-SG1 (#2339, the ONE occupancy arithmetic): the counter is HONEST -
\* it counts exactly the live STORY claims (the project-slot members;
\* reviewer claims are fleet members and ride a different counter -
\* #2339 deliverable 3, pkg/board/slots.go). A clear that forgets its
\* decrement (the counter-drift class) reddens this while SlotSanity may
\* stay green - the drift starves the gate instead of oversubscribing it.
SlotCounterTracksClaims ==
    slotInUse = Cardinality({s \in Story : ~IsNoClaim(claim[s])
                                       /\ claim[s].role = "implementer"})

\* IC-SG3 (the board-state veto): the idle-suspend heuristic's suspend
\* never coexists with pending non-terminal rows - the heuristic cannot
\* fire on the INDUCED idleness of a starved-but-pending board. (An
\* external suspend legitimately carries pending work; suspByHeuristic
\* marks the heuristic's own path - the veto is ITS discipline.)
SuspendVeto == ~(suspended /\ suspByHeuristic /\ PendingRows)

\* IC-SG4 (the dispatch-vs-done race): a claim is never MINTED on a
\* done/failed row - the #2339 fix's stage predicates at every claim-mint
\* write. Checked as a TRANSITION property (the state form cannot see the
\* race: the mint atomically moves the settled row to in_progress, so no
\* state ever shows a terminal row holding a claim - the violation lives
\* in the STEP, which is exactly the 2m36s-after-done shape). At every
\* step, a row that is terminal in the PRE-state carries no token in the
\* POST-state: the only exits from a terminal row are claim-less (Rearm's
\* failed -> backlog), never a mint.
NoClaimOnTerminal == \A s \in Story :
    []( [ (stage[s] \in {"done", "failed"}) => claim'[s].token = 0 ]_vars )

\* --- the 2026-12-27 invariants (the wedge-liveness class, IC-WL) ---------

\* IC-WL0 (well-formedness): only a live, un-killed implementer claim on
\* an in_progress row can be working - every claim clear and every kill
\* resets the flag.
WorkingNeedsLiveSession == \A s \in Story :
    working[s] => /\ stage[s] = "in_progress"
                  /\ ~IsNoClaim(claim[s])
                  /\ claim[s].role = "implementer"
                  /\ ~sessGone[s]

\* IC-WL1 (the incident): a row is never failed out of in_progress while
\* its holder session is working. The 2026-12-27 shape - board progress
\* stale 100 minutes, the session mid-lint 5 minutes ago - is a working
\* session; dropping ~working from Wedge reddens this (born-red).
NoWedgeWhileWorking == \A s \in Story :
    []( [ (stage[s] = "in_progress" /\ stage'[s] = "failed") => ~working[s] ]_vars )

\* IC-WL2 (the active claim is never taken): while the holder session is
\* working, the PLATFORM never clears its claim - the only clear of a
\* working claim is the worker's own forward write (in_progress ->
\* in_review). Reverting Tick's deferral reddens this (born-red).
ActiveClaimNeverTaken == \A s \in Story :
    []( [ (working[s] /\ ~IsNoClaim(claim[s]) /\ IsNoClaim(claim'[s]))
          => \/ stage'[s] = "in_review"
             \* IC-MC: the human close of a paused story (its worker was
             \* halted) is not the platform taking the claim
             \/ stage'[s] = "done" /\ closed'[s] ]_vars )

\* IC-WL3 (detection preserved): a lease-due implementer claim whose
\* session is NOT working (idle, no tool progress, dead) is still
\* wedge-able - the fix narrows the verdict to idle sessions, it does
\* not remove it.
StuckIsWedgeable == \A s \in Story :
    (/\ ~suspended
     /\ stage[s] = "in_progress"
     /\ ~IsNoClaim(claim[s])
     /\ claim[s].role = "implementer"
     /\ claim[s].expiry \leq now
     /\ ~working[s]
     /\ ~pressured
     /\ ~escalated[s]
     /\ ~Sheltered(s)) => ENABLED Wedge(s)

\* --- the 2026-12-27 invariants (the backpressure class, IC-BP) ----------

\* IC-BP1 (the incident: three working stories wedge-failed under 100%
\* CPU / 98% memory): neither the lease sweep nor the wedge verdict takes
\* a claim while the pod is under backpressure. The only clear of a live
\* claim under pressure is the worker's own forward write (in_review
\* entry) or a reviewer verdict. Dropping ~pressured from Cleared
\* reddens this (born-red M8).
NoLapseUnderPressure == \A s \in Story :
    []( [ (pressured /\ now' # now /\ ~IsNoClaim(claim[s])) => ~IsNoClaim(claim'[s]) ]_vars )
NoWedgeUnderPressure == \A s \in Story :
    []( [ (pressured /\ stage[s] = "in_progress" /\ stage'[s] = "failed") => FALSE ]_vars )

\* IC-BP2 (aging resumes): the freeze is pressure-scoped - once the
\* pressure is clear, a lapsed claim of a non-working session is cleared
\* by the next sweep exactly as before (the freeze is not a permanent
\* lease). A Tick that renews regardless of pressure reddens this
\* (born-red M9).
\* (IC-EW refinement: an owner-question row and a row the event-wait hold
\* shelters are the two other renew-in-place classes - excluded from the
\* antecedent; EventWaitAgingResumes below pins the hold's own bound.)
PressureAgingResumes == \A s \in Story :
    []( [ (~pressured /\ now' # now /\ Lapsed(s) /\ ~working[s] /\ ~escalated[s] /\ ~Sheltered(s))
          => IsNoClaim(claim'[s]) ]_vars )

\* IC-BP3 (admission): no claim is minted under backpressure - the
\* memory guard's deferral at every mint site (pkg/board/admission.go;
\* admissionDeferred folds the debounced state in).
NoMintUnderPressure ==
    pressured => /\ ~ENABLED EngineClaim
                 /\ ~ENABLED TheReclaim

\* IC-MB1 (the 0.44.80 sidecar canary, 2026-12-28): a BLIND memory source
\* never admits - while the reporter cannot read the workspace's memory,
\* no claim of any kind (engine claim, re-claim, reviewer claim) is
\* minted into the workspace. The pre-fix reporter went silent or sent
\* no memory figures and the guard read OPEN: unbounded spawns into a
\* pod the board could not see (the OOM busy-forever class, #2596).
\* Born-red: NEG_BlindSourceAdmits (BlindSourceDefers = FALSE).
NoMintWhileMemoryBlind ==
    memBlind => /\ ~ENABLED EngineClaim
                /\ ~ENABLED TheReclaim
                /\ ~ENABLED TheReviewerClaim

\* --- the 2026-12-27 invariants (the typed event-wait class, IC-EW) -------

\* IC-EW0 (well-formedness): a declared wait and an owner question live
\* only on a live implementer claim of an in_progress row - every claim
\* clear resets them; the deadline never exceeds the declared bound; a
\* row is never both waiting on an event and parked for the owner.
\* IC-RW: a declared wait may also live on a REVIEWER's in_review claim
\* (never an owner question there), and a recorded verdict leaves no
\* wait behind (the verdict clears it - dropping the clear from a verdict
\* action reddens this).
EventWaitWellFormed == \A s \in Story :
    /\ escalated[s] =>
          /\ stage[s] = "in_progress"
          /\ ~IsNoClaim(claim[s])
          /\ claim[s].role = "implementer"
    /\ WaitDeclared(s) =>
          /\ ~IsNoClaim(claim[s])
          /\ \/ stage[s] = "in_progress" /\ claim[s].role = "implementer"
             \/ stage[s] = "in_review" /\ claim[s].role = "reviewer"
    /\ waitUntil[s] \leq now + MaxWait
    /\ ~(WaitDeclared(s) /\ escalated[s])
    /\ answered[s] # "none" => ~WaitDeclared(s)

\* IC-EW1 (the incident): while a row's typed event-wait is ACTIVE (its
\* deadline not yet passed), no step escalates it (stuck_turn - the
\* incident's two pages), fails it (the wedge verdict), or lapses its
\* claim (the sweep's clear). The worker's own advance and the
\* resume-time reap of a DEAD session stay open. Disarming the hold
\* reddens this (born-red NEG_EventWaitNoHold).
\* IC-RW: the fourth clause is the REAP ARM's hold - no step ends an
\* active-wait claim in place (same stage) while its session lives: the
\* only same-stage clears allowed are the dead-session reaps. An
\* in_review event-waiting reviewer reaped while waiting reddens this
\* (born-red NEG_ReviewerEventWaitReaped).
\* (The quantifier sits INSIDE the box so TLC names the property in a
\* counterexample - the negatives lane matches the violation by name.)
NoEscalationWhileWaitingOnEvent ==
    [][ \A s \in Story :
          WaitActive(s) =>
            /\ ~(~escalated[s] /\ escalated'[s])
            /\ ~(stage[s] = "in_progress" /\ stage'[s] = "failed")
            /\ ((now' # now /\ ~IsNoClaim(claim[s])) => ~IsNoClaim(claim'[s]))
            /\ ((~IsNoClaim(claim[s]) /\ IsNoClaim(claim'[s]) /\ stage'[s] = stage[s])
                  => sessGone[s]) ]_vars

\* IC-EW2 (the bound still escalates): a lease-due row whose event-wait
\* outlived its deadline can always be escalated "wait expired" (outside
\* the suspension and pressure freezes, which hold everything). An
\* unbounded hold reddens this (born-red NEG_EventWaitUnbounded).
EventWaitExpiryEscalates == \A s \in Story :
    (/\ ~suspended
     /\ ~pressured
     /\ stage[s] = "in_progress"
     /\ ~IsNoClaim(claim[s])
     /\ claim[s].role = "implementer"
     /\ claim[s].expiry \leq now
     /\ WaitExpired(s)
     /\ ~escalated[s]) => ENABLED WaitExpire(s)

\* IC-EW3 (aging resumes past the bound): the hold is wait-scoped - a
\* lapsed, non-working, unpressured, unparked claim whose wait EXPIRED
\* (or never existed) is not renewed by the hold: the sweep clears it
\* (production escalates the expiry first - WaitExpire - an
\* over-approximation the model leaves open).
EventWaitAgingResumes == \A s \in Story :
    []( [ (/\ now' # now /\ ~pressured /\ Lapsed(s) /\ ~working[s] /\ ~escalated[s]
           /\ ~WaitActive(s)) => IsNoClaim(claim'[s]) ]_vars )

\* --- the 2026-12-29 invariants (the refused-verdict class, IC-RV) ------

\* IC-RV1: a valid fail verdict is never refused - the requeue mints
\* nothing, so no gate can refuse it (no row ever holds an answered
\* "fail").
FailVerdictNeverRefused == \A s \in Story : answered[s] # "fail"

\* IC-RV2 (owner decision 2026-12-30): a fail verdict is NOT a failure -
\* the requeue (and the review-round cap's terminus) raises neither the
\* strike count nor the attempts. (The quantifier sits INSIDE the box so
\* TLC names the property in a counterexample.)
ValidFailNeverCostsAStrike ==
    [][ \A s \in Story : (stage[s] = "in_review" /\ stage'[s] \in {"backlog", "failed"}) =>
                            (failures'[s] = failures[s] /\ attempts'[s] = attempts[s]) ]_vars

\* IC-RV4 (the requeue priority, candidateSQL's ORDER BY): every claim
\* minted from backlog takes the FIRST candidate - a never-started row
\* only when no re-queued candidate exists, a re-queued one only when no
\* earlier-re-queued candidate exists (FIFO by requeued_at, then id).
RequeuePriority ==
    [][ \A s \in Story : (stage[s] = "backlog" /\ stage'[s] = "in_progress") =>
          \A r \in Story \ {s} : Candidate(r) => ~OrderedBefore(r, s) ]_vars

\* IC-RV3 (the second instance - any refused verdict): the strike
\* exemption covers every recorded refusal, the Done guard's refused
\* approve included (tsk-wooden-nutmeg-stencils). Reaping an answered
\* reviewer for a strike reddens this (born-red NEG_RefusedVerdictStrike).
RefusedVerdictNeverCostsAStrike ==
    [][ \A s \in Story : answered[s] # "none" => failures'[s] \leq failures[s] ]_vars

\* --- the 2027-01-01 invariants (the manual close, IC-MC) -------------------

\* IC-MC1 (releases nothing it doesn't hold): the manual close frees the
\* story slot exactly when the row held an implementer claim, and touches
\* no other row's claim. A close that frees a slot on every close (the
\* naive copy of the in-flight done arm) reddens this while a backlog row
\* is closed beside a live claim (born-red NEG_ManualCloseReleasesUnheld).
\* (The quantifier sits INSIDE the box so TLC names the property.)
ManualCloseReleasesOnlyWhatItHolds ==
    [][ \A s \in Story : (~closed[s] /\ closed'[s]) =>
          /\ slotInUse - slotInUse' = IF ~IsNoClaim(claim[s]) /\ claim[s].role = "implementer" THEN 1 ELSE 0
          /\ \A r \in Story \ {s} : claim'[r] = claim[r] ]_vars

\* --- the 2026-12-30 invariants (the phantom-reap-of-a-waiter class, IC-PW) -

\* IC-PW1 (the incident): a reap of a claim whose event-wait is ACTIVE
\* never costs the story a strike - the dead-session reaps release it
\* (nobody can finish it) without billing the loss of a session that
\* idled by design. Charging the implementer phantom reap reddens this
\* (born-red NEG_PhantomReapStrikesEventWaiter: claim, declare, the
\* session gone, the reap strikes); charging the reviewer's dead-session
\* reap reddens it too (born-red NEG_ReviewerReapStrikesEventWaiter: the
\* incident's reviewer on CI).
\* (The quantifier sits INSIDE the box so TLC names the property in a
\* counterexample - the negatives lane matches the violation by name.)
NoStrikeForReapWhileWaitingOnEvent ==
    [][ \A s \in Story : WaitActive(s) => failures'[s] \leq failures[s] ]_vars

-----------------------------------------------------------------------------

(************************ LIVENESS ******************************************)

\* The resume-time reconcile unstalls the wedge (IC-SG2): whenever the
\* board is suspended with dispatchable work and the slots are usable
\* after the reconcile (free now, or held by a dead lease the Resume will
\* reap), the dispatcher eventually mints a claim - a live claim with an
\* ALIVE holder session (LiveFreshClaim is false exactly on the wedge
\* states: every live claim is a dead lease or none exists).
\*
\* Fairness: the RESUME machinery is weak-fair (a suspension does not
\* persist forever once entered); the DISPATCH is STRONG-fair (SF, not
\* WF): the dispatch is retried on every reconcile cycle, so a mint that
\* is enabled infinitely OFTEN must eventually fire - weak fairness is
\* too weak here because the suspend/resume flicker breaks ENABLED's
\* continuity (the SuspendExternal/Resume loop makes every awake state a
\* fresh dispatch window; WF would let the dispatch refuse every window).
\* The Tick sweep is deliberately UNFAIR: the property must not NEED the
\* expiry sweep - the 2026-12-15 wedge sat entirely inside the 24h lease
\* window, and the proof is stronger for not assuming the poll arrives.
\* (The mint-surface wrapper TheReclaim below is the SAME operator the
\* slot-gate invariant uses - one surface, one arithmetic.)

\* (2026-12-28, IC-MB: the promise also assumes WF_engineVars(MemSourceRestored)
\* - a blind interval ends. A PERMANENTLY blind workspace defers forever
\* by design: fail loud, never admit blind.)
ResumeUnstarves ==
    /\ WF_engineVars(Resume)
    /\ WF_engineVars(PressureClear)
    /\ WF_engineVars(MemSourceRestored)
    /\ SF_engineVars(EngineClaim)
    /\ SF_engineVars(TheReclaim)
    => []( (suspended /\ DispatchableWork /\ SlotsUsableAfterReap) => <> LiveFreshClaim )

\* (2026-12-28: MemSourceRestored is weak-fair - a blind interval ends;
\* production: the supervisor answers again, or the pod dies and the
\* sample goes stale. A PERMANENTLY blind workspace defers forever by
\* design - fail loud, never admit blind - which the liveness property
\* does not, and must not, promise past.)

\* IC-RV5 (no starvation of a re-queued story): a re-queued row that keeps
\* meeting an open seat is eventually re-picked. The dispatch's strong
\* fairness makes the mint fire; RequeuePriority + the monotone requeue
\* key make the row the head of the candidate order within at most
\* NStories picks. A candidate predicate that skips re-queued rows
\* reddens this (born-red NEG_RequeueNeverRepicked: the story parks in
\* backlog forever with the seat free).
\* (Stated from every point where the row waits - the [] wrapper - so the
\* initial not-yet-re-queued state cannot satisfy it vacuously.)
RequeuedEventuallyRepicked ==
    \A s \in Story :
        [](RequeueWaiting(s) => (([]<>(RequeueWaiting(s) /\ SeatOpen)) => <>(~RequeueWaiting(s))))

Fairness == /\ WF_engineVars(Resume)
            /\ WF_engineVars(PressureClear)
            /\ WF_engineVars(MemSourceRestored)
            /\ SF_engineVars(EngineClaim)
            /\ SF_engineVars(TheReclaim)

StateConstraint == now < 3 /\ nextToken < 7

Spec == Init /\ [][Next]_vars /\ Fairness

=============================================================================
