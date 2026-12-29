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
          ReapHoldsEventWait \* the resume-time reap holds an event-waiting
                            \* claim whose session is not deleted (#2699;
                            \* FALSE = NEG_ReapActiveEventWait)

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
          procGone,    \* the holder session's PROCESS is gone (refresh-
                       \* killed; the 24h lease outlives it). The session
                       \* itself may still exist and be resumable.
          sessDeleted, \* the holder SESSION is deleted (tombstoned in
                       \* session_index - #2706): nothing can resume it.
                       \* A deleted session has no process (sessDeleted =>
                       \* procGone).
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
          \* --- the 2026-12-27 typed event-wait state (IC-EW) ------------
          waitUntil,   \* the declared event-wait's deadline (now + MaxWait at
                       \* board_wait{waitOn:event}); 0 = no event-wait. The
                       \* production clock is the wait_declared audit row.
          escalated    \* the row is parked as an owner question
                       \* (pending_input, origin stuck_turn - the claim
                       \* HELD): the stuck_turn arms and the wait-expired
                       \* terminus. A parked row is not a ladder victim.

vars == << stage, claim, attempts, cooldown, crit, evidence, now, nextToken,
          slotInUse, suspended, suspByHeuristic, procGone, sessDeleted, working, pressured,
          waitUntil, escalated >>

Story == 1..NStories
Worker == 1..NWorkers
Criterion == 1..NCrit
Stage == { "backlog", "in_progress", "in_review", "done", "failed" }

NoClaim == [holder |-> 1, token |-> 0, role |-> "implementer", expiry |-> 0]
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
Blocked(s) == \E d \in Deps[s] : stage[d] # "done"

Ready(s) == /\ stage[s] = "backlog"
             /\ ~Blocked(s)
             /\ cooldown[s] \leq now
             /\ IsNoClaim(claim[s])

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

\* THE CHAIN CHECK'S EVENT-WAIT HOLD (#2699, pkg/board/resume_reconcile.go):
\* an event-waiting claim has no running process BY DESIGN (the worker
\* ended its turn; the board's event wake resumes the SESSION), so process
\* evidence cannot discriminate it. It is held while its session still
\* exists (not tombstoned) in the session index, and reaped once the
\* session is deleted. Production keys on wait_on = 'event' regardless of
\* the deadline (EventWaitMax escalates an over-long wait), so the model
\* keys on WaitDeclared, not WaitActive.
ReapHeld(s) == /\ ReapHoldsEventWait
               /\ WaitDeclared(s)
               /\ ~sessDeleted[s]

\* A dead lease: the claim record (and its slot) is live while the
\* holder session's process is gone (the refresh-killed class - the lease
\* outlives the process, the Tick sweep is expiry-based and does not
\* observe it) and the event-wait hold does not shelter it.
DeadLease(s) == ~IsNoClaim(claim[s]) /\ procGone[s] /\ ~ReapHeld(s)

\* Slots usable once the resume-time reconcile has reaped the dead
\* leases: free now, or held by a lease the reconcile will reap.
SlotsUsableAfterReap == slotInUse < WorkerSlots \/ \E s \in Story : DeadLease(s)

\* A live claim whose holder session is ALIVE - a fresh mint (every mint
\* births a session; RefreshKill marks the dead ones). The observable of
\* "the dispatcher minted a claim": true at a state where it was false
\* implies a mint happened in between.
LiveFreshClaim == \E s \in Story : ~IsNoClaim(claim[s]) /\ ~procGone[s]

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
        /\ procGone   = [s \in Story |-> FALSE]
        /\ sessDeleted = [s \in Story |-> FALSE]
        /\ working    = [s \in Story |-> FALSE]
        /\ pressured  = FALSE
        /\ waitUntil  = [s \in Story |-> 0]
        /\ escalated  = [s \in Story |-> FALSE]

\* The engine claims the FIFO-first ready story and assigns a worker.
\* THE SLOT GATE (IC-SG1): the mint is refused when the slots are full -
\* in_use < WorkerSlots is the hard gate at EVERY claim mint, and the
\* mint consumes one slot. The engine is down while suspended (the pod
\* is deleted): every engine action is gated on ~suspended.
EngineClaim == /\ ~suspended
               /\ ~pressured   \* admission deferral (2026-12-27): no mint under backpressure
               /\ \E w \in Worker :
                    LET ready == {s \in Story : Ready(s)}
                    IN /\ ready # {}
                       /\ slotInUse < WorkerSlots
                       /\ LET s == CHOOSE x \in ready : \A y \in ready : x \leq y
                          IN /\ stage'    = [stage EXCEPT ![s] = "in_progress"]
                             /\ claim'    = [claim EXCEPT ![s] = [holder |-> w,
                                                                  token  |-> nextToken + 1,
                                                                  role   |-> "implementer",
                                                                  expiry |-> now + LeaseTime]]
                             /\ attempts' = [attempts EXCEPT ![s] = @ + 1]
                             /\ nextToken' = nextToken + 1
                             /\ slotInUse' = slotInUse + 1
                             /\ procGone' = [procGone EXCEPT ![s] = FALSE]
                             /\ sessDeleted' = [sessDeleted EXCEPT ![s] = FALSE]
                             /\ working' = [working EXCEPT ![s] = FALSE]
                             /\ UNCHANGED << pressured, crit, evidence, cooldown, now,
                                             suspended, suspByHeuristic, waitUntil, escalated >>

\* A dead holder session cannot act: the lease persists but the SESSION
\* is gone (the refresh-killed class). The work actions are gated on
\* ~procGone - the wedge rows sit frozen until the lease is reaped.
Heartbeat(s, w) == /\ ~suspended
                   /\ ~procGone[s]
                   /\ ~IsNoClaim(claim[s])
                   /\ claim[s].holder = w
                   /\ claim[s].role = "implementer"
                   /\ claim' = [claim EXCEPT ![s] = [@ EXCEPT !.expiry = now + LeaseTime]]
                   /\ UNCHANGED << pressured, stage, attempts, cooldown, crit, evidence, now, nextToken,
                                   slotInUse, procGone, sessDeleted, suspended, suspByHeuristic, working,
                                   waitUntil, escalated >>

\* in_progress -> in_review: the worker's claim is consumed; the row re-arms
\* (NoClaim) for the reviewer's claim. The implementer's slot is released.
ToReview(s, w) == /\ ~suspended
                  /\ ~procGone[s]
                  /\ stage[s] = "in_progress"
                  /\ ~IsNoClaim(claim[s])
                  /\ claim[s].holder = w
                  /\ claim[s].role = "implementer"
                  /\ stage' = [stage EXCEPT ![s] = "in_review"]
                  /\ claim' = [claim EXCEPT ![s] = NoClaim]
                  /\ slotInUse' = slotInUse - 1
                  /\ procGone' = [procGone EXCEPT ![s] = FALSE]
                  /\ sessDeleted' = [sessDeleted EXCEPT ![s] = FALSE]
                  /\ working' = [working EXCEPT ![s] = FALSE]
                  \* any worker-anchored advance clears the wait (stage.go)
                  /\ waitUntil' = [waitUntil EXCEPT ![s] = 0]
                  /\ escalated' = [escalated EXCEPT ![s] = FALSE]
                  /\ UNCHANGED << pressured, attempts, cooldown, crit, evidence, now, nextToken,
                                  suspended, suspByHeuristic >>

\* The reviewer claim mints a session too - but it is NOT a slot member
\* (#2339 deliverable 3, decided): worker_slots dials STORY-worker
\* concurrency; a reviewer claim rides the row's lifecycle tail (the
\* implementer's claim ENDED at review entry) and consumes WORKSPACE
\* fleet capacity, which is out of this per-project model's slot
\* arithmetic (composable - the fleet counter is a different cell).
\* The mint is therefore UNGATED by slotInUse and consumes no slot.
ReviewerClaim(s, w) == /\ ~suspended
                       /\ ~pressured   \* admission deferral (2026-12-27)
                       /\ stage[s] = "in_review"
                       /\ IsNoClaim(claim[s])
                       /\ claim' = [claim EXCEPT ![s] = [holder |-> w,
                                                         token  |-> nextToken + 1,
                                                         role   |-> "reviewer",
                                                         expiry |-> now + LeaseTime]]
                       /\ nextToken' = nextToken + 1
                       /\ procGone' = [procGone EXCEPT ![s] = FALSE]
                       /\ sessDeleted' = [sessDeleted EXCEPT ![s] = FALSE]
                       /\ UNCHANGED << pressured, stage, attempts, cooldown, crit, evidence, now,
                                       slotInUse, suspended, suspByHeuristic, working,
                                       waitUntil, escalated >>

\* The reviewer (in_review claimant) checks off a criterion. Workers cannot
\* self-certify (the #1946 ruling): the guard requires the reviewer claim.
CheckCriterion(s, c, w) == /\ ~suspended
                           /\ ~procGone[s]
                           /\ stage[s] = "in_review"
                           /\ ~IsNoClaim(claim[s])
                           /\ claim[s].holder = w
                           /\ claim[s].role = "reviewer"
                           /\ crit' = [crit EXCEPT ![s] = [@ EXCEPT ![c] = TRUE]]
                           /\ UNCHANGED << pressured, stage, claim, attempts, cooldown, evidence, now, nextToken,
                                           slotInUse, procGone, sessDeleted, suspended, suspByHeuristic, working,
                                           waitUntil, escalated >>

AttachEvidence(s, w) == /\ ~suspended
                        /\ ~procGone[s]
                        /\ stage[s] = "in_review"
                        /\ ~IsNoClaim(claim[s])
                        /\ claim[s].holder = w
                        /\ claim[s].role = "reviewer"
                        /\ evidence' = [evidence EXCEPT ![s] = TRUE]
                        /\ UNCHANGED << pressured, stage, claim, attempts, cooldown, crit, now, nextToken,
                                        slotInUse, procGone, sessDeleted, suspended, suspByHeuristic, working,
                                        waitUntil, escalated >>

\* Approve: the Done guard - ALL criteria met AND evidence, else refusal.
\* The claim being cleared is the REVIEWER's - it holds no project slot
\* (fleet member, #2339 deliverable 3), so no slot arithmetic here.
Approve(s, w) == /\ ~suspended
                 /\ ~procGone[s]
                 /\ stage[s] = "in_review"
                 /\ ~IsNoClaim(claim[s])
                 /\ claim[s].holder = w
                 /\ claim[s].role = "reviewer"
                 /\ \A c \in Criterion : crit[s][c]
                 /\ evidence[s]
                 /\ stage' = [stage EXCEPT ![s] = "done"]
                 /\ claim' = [claim EXCEPT ![s] = NoClaim]
                 /\ procGone' = [procGone EXCEPT ![s] = FALSE]
                 /\ sessDeleted' = [sessDeleted EXCEPT ![s] = FALSE]
                 /\ UNCHANGED << pressured, attempts, cooldown, crit, evidence, now, nextToken,
                                 slotInUse, suspended, suspByHeuristic, working,
                                 waitUntil, escalated >>

\* The re-claim: a bounced story (in_progress, claim dropped by Fail's
\* ELSE arm) re-enters the pool through the engine, gated by the same
\* predicates a backlog claim checks (dependencies still done, cooldown
\* passed) - and the re-claim CONSUMES AN ATTEMPT, same as the first
\* claim: attempts is the claim counter that drives Fail's cap arm.
\* Without the increment the escalation ladder is dead: attempts stays
\* at 1, Fail never escalates, "failed" is unreachable, Rearm 0:0
\* (the round-6 review finding, measured). The re-claim is ALSO a mint:
\* the slot gate applies and a slot is consumed.
Reclaim(s, w) == /\ ~suspended
               /\ ~pressured   \* admission deferral (2026-12-27)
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
               /\ procGone' = [procGone EXCEPT ![s] = FALSE]
               /\ sessDeleted' = [sessDeleted EXCEPT ![s] = FALSE]
               /\ working' = [working EXCEPT ![s] = FALSE]
               /\ UNCHANGED << pressured, stage, cooldown, crit, evidence, now,
                               suspended, suspByHeuristic, waitUntil, escalated >>

\* Fail: findings embedded, bounce to a fresh implementer; at the cap
\* (attempts, the CLAIM counter - EngineClaim and Reclaim each consume
\* one) the failure terminus + cooldown take over (the escalation
\* ladder). The bounced row (in_progress, NoClaim) re-enters the pool
\* through Reclaim above, exactly as a backlog row enters through
\* EngineClaim. Both arms clear the reviewer claim - which holds no
\* project slot (fleet member, #2339 deliverable 3), so no slot
\* arithmetic here; the bounced row re-claims THROUGH the gate.
Fail(s, w) == /\ ~suspended
              /\ ~procGone[s]
              /\ stage[s] = "in_review"
              /\ ~IsNoClaim(claim[s])
              /\ claim[s].holder = w
              /\ claim[s].role = "reviewer"
              /\ IF attempts[s] \geq MaxAttempts
                 THEN /\ stage'    = [stage EXCEPT ![s] = "failed"]
                      /\ cooldown' = [cooldown EXCEPT ![s] = now + Cooldown]
                 ELSE /\ stage' = [stage EXCEPT ![s] = "in_progress"]
                      /\ cooldown' = cooldown
              /\ claim'    = [claim EXCEPT ![s] = NoClaim]
              /\ procGone' = [procGone EXCEPT ![s] = FALSE]
              /\ sessDeleted' = [sessDeleted EXCEPT ![s] = FALSE]
              /\ UNCHANGED << pressured, attempts, crit, evidence, now, nextToken,
                              slotInUse, suspended, suspByHeuristic, working,
                              waitUntil, escalated >>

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
            /\ UNCHANGED << pressured, claim, crit, evidence, now, nextToken,
                            slotInUse, procGone, sessDeleted, suspended, suspByHeuristic, working,
                            waitUntil, escalated >>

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
\* lease (the frozen row holds its claim for the owner's call).
Lapsed(s) == ~IsNoClaim(claim[s]) /\ claim[s].expiry < now + 1
Cleared(s) == Lapsed(s) /\ ~working[s] /\ ~pressured /\ ~escalated[s] /\ ~Sheltered(s)
Tick == /\ ~suspended
        /\ now' = now + 1
        /\ claim' = [s \in Story |-> IF Cleared(s) THEN NoClaim
                                    ELSE IF Lapsed(s)
                                         THEN [claim[s] EXCEPT !.expiry = now + 1 + LeaseTime]
                                         ELSE claim[s]]
        /\ slotInUse' = slotInUse
                        - Cardinality({s \in Story : Cleared(s) /\ claim[s].role = "implementer"})
        /\ procGone' = [s \in Story |-> IF Cleared(s) THEN FALSE ELSE procGone[s]]
        /\ sessDeleted' = [s \in Story |-> IF Cleared(s) THEN FALSE ELSE sessDeleted[s]]
        /\ working'  = [s \in Story |-> IF Cleared(s) THEN FALSE ELSE working[s]]
        /\ waitUntil' = [s \in Story |-> IF Cleared(s) THEN 0 ELSE waitUntil[s]]
        /\ UNCHANGED << pressured, stage, attempts, cooldown, crit, evidence, nextToken,
                        suspended, suspByHeuristic, escalated >>

\* --- the 2026-12-15 machinery: kill / suspend / resume-reconcile ---------

\* The environment: the harness refresh kills the holder session PROCESSES
\* of the live claims WHOLESALE (the 2026-12-15 refresh event). The claims
\* - the 24h leases - SURVIVE the kill: the lease outlives the process,
\* the slot stays counted, the expiry sweep does not observe it. This is
\* the wedge's premise. The SESSIONS survive too (session_index rows
\* persist across a pod recreation): a kill is procGone, never
\* sessDeleted. (Partial kills are out of scope: the incident's refresh
\* was wholesale.)
RefreshKill == /\ \E s \in Story : ~IsNoClaim(claim[s]) /\ ~procGone[s]
               /\ procGone' = [s \in Story |-> IF ~IsNoClaim(claim[s])
                                              THEN TRUE ELSE procGone[s]]
               \* a dead session emits nothing: it is not working
               /\ working' = [s \in Story |-> IF ~IsNoClaim(claim[s])
                                             THEN FALSE ELSE working[s]]
               /\ UNCHANGED << pressured, stage, claim, attempts, cooldown, crit, evidence, now, nextToken,
                               slotInUse, suspended, suspByHeuristic, sessDeleted, waitUntil, escalated >>

\* The environment: the holder SESSION of a live claim is deleted (the
\* owner deletes it; the durable tombstone, #2706 - a deleted session is
\* never re-minted). The process dies with it. The claim record - the
\* lease - survives: only a reap or the sweep converges it. A deletion
\* can land at any time, suspended or not (it is a control-plane write).
SessionDelete(s) == /\ ~IsNoClaim(claim[s])
                    /\ ~sessDeleted[s]
                    /\ sessDeleted' = [sessDeleted EXCEPT ![s] = TRUE]
                    /\ procGone'    = [procGone EXCEPT ![s] = TRUE]
                    /\ working'     = [working EXCEPT ![s] = FALSE]
                    /\ UNCHANGED << pressured, stage, claim, attempts, cooldown, crit, evidence, now,
                                    nextToken, slotInUse, suspended, suspByHeuristic, waitUntil,
                                    escalated >>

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
               /\ UNCHANGED << stage, claim, attempts, cooldown, crit, evidence, now, nextToken,
                               slotInUse, procGone, sessDeleted, working, waitUntil, escalated >>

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
                   /\ UNCHANGED << stage, claim, attempts, cooldown, crit, evidence, now, nextToken,
                                   slotInUse, procGone, sessDeleted, working, waitUntil, escalated >>

\* THE RESUME-TIME LEASE RECONCILE (IC-SG2): reaps every lease whose
\* holder process is gone (DeadLease) BEFORE the dispatch resumes - the reap and the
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
\* THE EVENT-WAIT HOLD (#2699): a claim with a declared event-wait whose
\* session still exists (ReapHeld - procGone but ~sessDeleted) is NOT a
\* DeadLease and survives the reap: the board's event wake resumes the
\* session (EventFires below). Once the session is deleted the claim is
\* reaped as before. Pinned by EventWaitHeldWhileSessionExists (born-red:
\* NEG_ReapActiveEventWait, ReapHoldsEventWait = FALSE).
\* The engine is down while suspended: nothing else moves; the frozen
\* board rides through the suspension unchanged.
Resume == /\ suspended
          /\ LET reaped == {s \in Story : DeadLease(s)}
             IN /\ claim' = [s \in Story |-> IF s \in reaped THEN NoClaim ELSE claim[s]]
                /\ slotInUse' = slotInUse
                                - Cardinality({s \in reaped : claim[s].role = "implementer"})
                /\ procGone' = [s \in Story |-> IF s \in reaped THEN FALSE ELSE procGone[s]]
                /\ sessDeleted' = [s \in Story |-> IF s \in reaped THEN FALSE ELSE sessDeleted[s]]
                /\ suspended' = FALSE
                /\ suspByHeuristic' = FALSE
                \* a reaped claim's wait and owner question die with it (resume_reconcile.go)
                /\ waitUntil' = [s \in Story |-> IF s \in reaped THEN 0 ELSE waitUntil[s]]
                /\ escalated' = [s \in Story |-> IF s \in reaped THEN FALSE ELSE escalated[s]]
                /\ UNCHANGED << pressured, stage, attempts, cooldown, crit, evidence, now, nextToken,
                                working >>

\* --- the 2026-12-27 machinery: session activity / the wedge verdict -----

\* The environment: the holder session's ACTIVITY flips (a turn starts or
\* settles; a tool call runs; frames stream). Only a LIVE session on a
\* live implementer claim can be working - a dead (procGone) session
\* emits nothing.
WorkerActivity(s) == /\ ~suspended
                     /\ ~procGone[s]
                     /\ stage[s] = "in_progress"
                     /\ ~IsNoClaim(claim[s])
                     /\ claim[s].role = "implementer"
                     /\ working' = [working EXCEPT ![s] = ~@]
                     /\ UNCHANGED << pressured, stage, claim, attempts, cooldown, crit, evidence, now,
                                     nextToken, slotInUse, procGone, sessDeleted, suspended, suspByHeuristic,
                                     waitUntil, escalated >>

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
            /\ procGone'  = [procGone EXCEPT ![s] = FALSE]
            /\ sessDeleted' = [sessDeleted EXCEPT ![s] = FALSE]
            /\ working'   = [working EXCEPT ![s] = FALSE]
            /\ waitUntil' = [waitUntil EXCEPT ![s] = 0]
            /\ UNCHANGED << pressured, attempts, crit, evidence, now, nextToken,
                            suspended, suspByHeuristic, escalated >>

\* --- the 2026-12-27 machinery: board backpressure ------------------------

\* The environment: the pod's DEBOUNCED pressure state flips (the engine's
\* start/clear dwell over the reporter's hysteresis latches -
\* pkg/board/pressure_state.go). Only a running (unsuspended) pod reports.
PressureStart == /\ ~suspended
                 /\ ~pressured
                 /\ pressured' = TRUE
                 /\ UNCHANGED << stage, claim, attempts, cooldown, crit, evidence, now, nextToken,
                                 slotInUse, suspended, suspByHeuristic, procGone, sessDeleted, working,
                                 waitUntil, escalated >>
PressureClear == /\ pressured
                 /\ pressured' = FALSE
                 /\ UNCHANGED << stage, claim, attempts, cooldown, crit, evidence, now, nextToken,
                                 slotInUse, suspended, suspByHeuristic, procGone, sessDeleted, working,
                                 waitUntil, escalated >>

\* --- the 2026-12-27 machinery: the typed event-wait (IC-EW) ---------------

\* board_wait{waitOn:event} (pkg/board/wait.go declareWaitTx): the claim
\* holder declares ONE event-wait on its live implementer claim; the
\* deadline is the max-wait bound (the condition grammar carries none).
\* A parked (escalated) row CONVERTS: the flag clears, the event-wait
\* takes over (the verb's documented conversion).
DeclareEventWait(s, w) == /\ ~suspended
                          /\ ~procGone[s]
                          /\ stage[s] = "in_progress"
                          /\ ~IsNoClaim(claim[s])
                          /\ claim[s].holder = w
                          /\ claim[s].role = "implementer"
                          /\ ~WaitDeclared(s)
                          /\ waitUntil' = [waitUntil EXCEPT ![s] = now + MaxWait]
                          /\ escalated' = [escalated EXCEPT ![s] = FALSE]
                          /\ UNCHANGED << pressured, stage, claim, attempts, cooldown, crit, evidence, now,
                                          nextToken, slotInUse, procGone, sessDeleted, suspended, suspByHeuristic,
                                          working >>

\* The environment: the declared event fires (the CI goes green / the PR
\* merges) and the wait clears - an exit that counts as advancement (the
\* worker's next stage move, or the wait broker's resolution).
\* THE EVENT WAKE (#2699): the board resumes the claim by prompting the
\* SESSION, so a held claim whose process is gone gets a live process
\* back - when the session still exists and the engine is up. A deleted
\* session has nothing to prompt: its process stays gone.
EventFires(s) == /\ WaitDeclared(s)
                 /\ waitUntil' = [waitUntil EXCEPT ![s] = 0]
                 /\ procGone' = [procGone EXCEPT ![s] = IF ~suspended /\ ~sessDeleted[s]
                                                       THEN FALSE ELSE @]
                 /\ UNCHANGED << pressured, stage, claim, attempts, cooldown, crit, evidence, now,
                                 nextToken, slotInUse, sessDeleted, suspended, suspByHeuristic,
                                 working, escalated >>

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
                /\ UNCHANGED << pressured, stage, claim, attempts, cooldown, crit, evidence, now,
                                nextToken, slotInUse, procGone, sessDeleted, suspended, suspByHeuristic, working >>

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
                 /\ UNCHANGED << pressured, stage, claim, attempts, cooldown, crit, evidence, now,
                                 nextToken, slotInUse, procGone, sessDeleted, suspended, suspByHeuristic, working >>

\* The owner answers the question (keep going): the flag clears, the
\* claim untouched - the row re-enters the ladder at its next lapse.
OwnerResolve(s) == /\ escalated[s]
                   /\ escalated' = [escalated EXCEPT ![s] = FALSE]
                   /\ UNCHANGED << pressured, stage, claim, attempts, cooldown, crit, evidence, now,
                                   nextToken, slotInUse, procGone, sessDeleted, suspended, suspByHeuristic,
                                   working, waitUntil >>

Next == \/ EngineClaim
        \/ \E s \in Story, w \in Worker : \/ Heartbeat(s, w)
                                         \/ ToReview(s, w)
                                         \/ ReviewerClaim(s, w)
                                         \/ AttachEvidence(s, w)
                                         \/ Approve(s, w)
                                         \/ Fail(s, w)
                                         \/ Reclaim(s, w)
                                         \/ DeclareEventWait(s, w)
        \/ \E s \in Story, c \in Criterion, w \in Worker :
               CheckCriterion(s, c, w)
        \/ \E s \in Story : Rearm(s)
        \/ \E s \in Story : WorkerActivity(s)
        \/ \E s \in Story : Wedge(s)
        \/ \E s \in Story : EventFires(s) \/ StuckTurn(s) \/ WaitExpire(s) \/ OwnerResolve(s)
        \/ Tick
        \/ RefreshKill
        \/ \E s \in Story : SessionDelete(s)
        \/ SuspendIdle
        \/ SuspendExternal
        \/ Resume
        \/ PressureStart
        \/ PressureClear

\* The story-claim mint surface as 0-arg actions (the ENABLED/fairness
\* forms - defined after the actions they quantify, as TLA+ requires).
\* The mint surface is the STORY-claim mints only: the reviewer mint is
\* not a slot member (#2339 deliverable 3) and does not appear in the
\* slot-gate surface.
TheReclaim == \E s \in Story, w \in Worker : Reclaim(s, w)

-----------------------------------------------------------------------------

TypeOK == /\ stage \in [Story -> Stage]
          /\ attempts \in [Story -> Nat]
          /\ now \in Nat
          /\ nextToken \in Nat
          /\ slotInUse \in Nat
          /\ suspended \in BOOLEAN
          /\ suspByHeuristic \in BOOLEAN
          /\ procGone \in [Story -> BOOLEAN]
          /\ sessDeleted \in [Story -> BOOLEAN]
          /\ working \in [Story -> BOOLEAN]
          /\ pressured \in BOOLEAN
          /\ waitUntil \in [Story -> Nat]
          /\ escalated \in [Story -> BOOLEAN]

\* At most one live claim per story, and claim tokens are globally unique.
ClaimExclusivity == \A s1, s2 \in Story :
    (claim[s1].token # 0 /\ claim[s2].token # 0) =>
        (s1 = s2 \/ claim[s1].token # claim[s2].token)

\* The Done guard: done implies all criteria met AND evidence.
DoneGuard == \A s \in Story :
    stage[s] = "done" => /\ \A c \in Criterion : crit[s][c]
                         /\ evidence[s]

\* Terminal rows hold no claim.
NoClaimWhenDone == \A s \in Story :
    stage[s] \in {"done", "failed", "backlog"} => IsNoClaim(claim[s])

\* A blocked story is never claimed (the ready-set predicate).
BlockedStaysBacklog == \A s \in Story :
    Blocked(s) => IsNoClaim(claim[s]) /\ stage[s] = "backlog"

\* Live claims hold fresh-or-just-lapsed leases.
LeaseSanity == \A s \in Story :
    ~IsNoClaim(claim[s]) => claim[s].expiry \geq now - 1

\* --- the 2026-12-15 invariants (each maps to its incident class) ---------

\* IC-SG1 (#2339, the slot gate): the occupancy counter never exceeds
\* worker_slots - at every state, whatever the claim/clear interleaving.
SlotSanity == slotInUse \leq WorkerSlots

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
                  /\ ~procGone[s]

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
          => stage'[s] = "in_review" ]_vars )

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

\* --- the 2026-12-27 invariants (the typed event-wait class, IC-EW) -------

\* IC-EW0 (well-formedness): a declared wait and an owner question live
\* only on a live implementer claim of an in_progress row - every claim
\* clear resets them; the deadline never exceeds the declared bound; a
\* row is never both waiting on an event and parked for the owner.
EventWaitWellFormed == \A s \in Story :
    /\ (WaitDeclared(s) \/ escalated[s]) =>
          /\ stage[s] = "in_progress"
          /\ ~IsNoClaim(claim[s])
          /\ claim[s].role = "implementer"
    /\ waitUntil[s] \leq now + MaxWait
    /\ ~(WaitDeclared(s) /\ escalated[s])

\* IC-EW1 (the incident): while a row's typed event-wait is ACTIVE (its
\* deadline not yet passed), no step escalates it (stuck_turn - the
\* incident's two pages), fails it (the wedge verdict), or lapses its
\* claim (the sweep's clear). The worker's own advance and the
\* resume-time reap of a DELETED session stay open (the reap of a live
\* session's wait is EventWaitHeldWhileSessionExists's subject). Disarming the hold
\* reddens this (born-red NEG_EventWaitNoHold).
\* (The quantifier sits INSIDE the box so TLC names the property in a
\* counterexample - the negatives lane matches the violation by name.)
NoEscalationWhileWaitingOnEvent ==
    [][ \A s \in Story :
          WaitActive(s) =>
            /\ ~(~escalated[s] /\ escalated'[s])
            /\ ~(stage[s] = "in_progress" /\ stage'[s] = "failed")
            /\ ((now' # now /\ ~IsNoClaim(claim[s])) => ~IsNoClaim(claim'[s])) ]_vars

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

\* --- the 2026-12-29 invariants (the chain check's event-wait hold, #2699) -

\* IC-SG2a (well-formedness): a deleted session has no process, and only
\* a live claim's session can be gone or deleted (every clear resets
\* both facts).
SessionFactsWellFormed == \A s \in Story :
    /\ sessDeleted[s] => procGone[s]
    /\ (procGone[s] \/ sessDeleted[s]) => ~IsNoClaim(claim[s])

\* IC-SG2b (the hold, #2699): the resume-time reap never takes the claim
\* of a row with a declared event-wait whose session still exists - its
\* process is gone by design, and the event wake resumes the session.
\* Resume is the only unsuspending step, so the reap is exactly the
\* steps with suspended /\ ~suspended'. A reap that ignores the hold
\* reddens this (born-red NEG_ReapActiveEventWait).
\* (The quantifier sits INSIDE the box so TLC names the property.)
EventWaitHeldWhileSessionExists ==
    [][ \A s \in Story :
          (/\ suspended /\ ~suspended'
           /\ ~IsNoClaim(claim[s])
           /\ WaitDeclared(s)
           /\ ~sessDeleted[s]) => ~IsNoClaim(claim'[s]) ]_vars

\* IC-SG2c (reaping preserved): the hold is session-scoped - a live claim
\* whose session is DELETED is reaped by the resume-time reconcile,
\* event-wait or not (a hold keyed on the wait alone reddens this).
DeletedSessionReaped ==
    [][ \A s \in Story :
          (/\ suspended /\ ~suspended'
           /\ ~IsNoClaim(claim[s])
           /\ sessDeleted[s]) => IsNoClaim(claim'[s]) ]_vars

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

ResumeUnstarves ==
    /\ WF_vars(Resume)
    /\ WF_vars(PressureClear)
    /\ SF_vars(EngineClaim)
    /\ SF_vars(TheReclaim)
    => []( (suspended /\ DispatchableWork /\ SlotsUsableAfterReap) => <> LiveFreshClaim )

Fairness == /\ WF_vars(Resume)
            /\ WF_vars(PressureClear)
            /\ SF_vars(EngineClaim)
            /\ SF_vars(TheReclaim)

StateConstraint == now < 3 /\ nextToken < 7

Spec == Init /\ [][Next]_vars /\ Fairness

=============================================================================
