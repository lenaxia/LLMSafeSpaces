---------------------------- MODULE TurnLifecycle ----------------------------
(***************************************************************************
 * The SERVER-AUTHORITATIVE turn lifecycle of design note 0081
 * (2026-12-27): the implementation spec for PR-3 (the interrupt protocol)
 * and PR-4 (durable asks). SessionTurnLifecycle.tla reproduces the
 * 2026-12-26 incident and checks an abstract fix. This module checks the
 * concrete protocol thread 220 designed, so its invariants are the ones the
 * code is implemented against.
 *
 * ACTORS: the harness (opencode: the turn, its live ask registry, its
 * transcript); agentd (the authority: projection, revision, interrupt
 * ledger, durable ask store, generation-change reconcile, lost-input
 * reaper, the #1732 infra-loss auto-resume, the answer-resume); one client
 * whose view and Stop request may be arbitrarily stale; restarts.
 *
 * THE PROTOCOL (0081 sections 3A-3C):
 *   - rev: agentd's per-session revision, bumped by every event agentd
 *     projects for the session (step start/end, ask, answer, status change,
 *     admission, recovery).
 *   - Interrupt USER carries if_turn and executes only if the in-flight
 *     turn is if_turn; otherwise it is refused as stale_turn.
 *   - Interrupt SYSTEM_STUCK_INPUT is issued only by the reaper, with the
 *     revision it observed. It executes only if, under the session lock:
 *     rev = if_rev, status BUSY, no pending input, a LIVE harness registry
 *     read shows no ask, and the tail part is a running question/permission.
 *     The reaper issues it after two sweeps that see the same stuck state
 *     with a sweep interval (Tick) between them. It then re-presents the
 *     tail tool's question as a recovered ask.
 *   - Durable asks: agentd persists each projected ask. On a harness
 *     generation change it reconciles. A durable ask missing from the
 *     registry becomes recovered (still pending, still answerable), the
 *     orphaned tool part is settled, the turn ends
 *     INTERRUPTED_AWAITING_INPUT, and the session is no longer BUSY.
 *     Answering a recovered ask delivers one idempotent resume prompt
 *     (inbox id msg_answer_<id>).
 *   - #1732: a turn cut by a restart is re-prompted once, unless the user
 *     re-engaged after the cut.
 *
 * VARIANT: "as_designed" is 0081 as written. "amended" adds the three
 * amendments the as-designed counterexamples call for (README:
 * TurnLifecycle):
 *   A1  #1732 does not resume a turn that ended INTERRUPTED_AWAITING_INPUT:
 *       that turn's resume belongs to the answer.
 *   A2  answering a recovered ask marks its durable row "answered". The row
 *       is deleted only when the resume prompt is admitted, and agentd
 *       re-drives it after a restart (the msg_answer_<id> dedupe makes the
 *       re-drive idempotent).
 *   A3  the reaper also recovers a DURABLE ask that is missing from the live
 *       registry across two sweeps: the harness lost it without a
 *       generation change agentd saw.
 * MC_TurnLifecycle.cfg checks "amended" in the lane.
 * Design_TurnLifecycle.cfg checks "as_designed" outside the lane; it is
 * expected to fail.
 *
 * MODELING CHOICES:
 *   - One session, one client. The stale-view hazards that remain once
 *     clients cannot auto-abort are the delayed Stop (a request in flight
 *     past its turn) and the answer. One client with a delayable request
 *     covers both.
 *   - The ask is two harness steps: ToolStart (the question tool part
 *     starts running in the transcript) and Register (the live registry
 *     holds the ask; agentd projects and persists it atomically with
 *     receiving the event). A restart between the two loses an ask that
 *     agentd never saw. That is the reaper's genuine case. Timing
 *     assumption: the ToolStart -> Register gap is shorter than one sweep
 *     interval, so Tick is disabled while it is open.
 *   - ADMIN interrupts are unconditional by design and outside I-A1. The
 *     board aborter is likewise out of scope.
 *   - A resume prompt starts a new turn (a new assistant message id), so
 *     turn ids count prompts plus resumes (MaxTurns).
 ***************************************************************************)
EXTENDS Naturals

CONSTANTS
    Variant,       \* "as_designed" | "amended"
    MaxPrompts,    \* user prompts per run
    MaxTurns,      \* turn ids: prompts plus resumes
    MaxAsks,
    MaxRestarts,   \* harness generation changes (env/credential reload, OOM, drain, pod restart)
    MaxDrops       \* asks lost by the harness WITHOUT a generation change agentd observes

Amended == Variant = "amended"
None == "none"
Turns == 1..MaxTurns
Outcomes == {"completed", "aborted_user", "aborted_system",
             "interrupted_awaiting_input", "provider_error", "empty_completion"}

VARIABLES
    hs,          \* harness: "idle" | "gen" | "ask" (executing a question tool)
    registering, \* the ask tool part runs but the registry does not hold the ask yet
    reg,         \* the harness's live ask registry holds the ask
    tailOpen,    \* the transcript tail is a running question/permission part
    parts,       \* the in-flight turn has content
    inflight,    \* agentd projection: the in-flight turn id, 0 = none
    busy,        \* agentd projection: status BUSY
    pending,     \* agentd projection: pending_inputs non-empty (live or recovered)
    durable,     \* durable ask row: "none" | "live" | "recovered" | "answered"
    recTurn,     \* the turn the recovered ask belongs to (0 = none)
    rev,         \* agentd per-session revision
    genChanged,  \* a harness generation change awaits agentd's reconcile
    answerDue,   \* as_designed: agentd's IN-MEMORY queued answer-resume
    infraDue,    \* #1732 owes turn infraFor one re-prompt
    infraFor,
    engagedAfter,\* turn id the user re-engaged after (answered its recovered ask); 0 = none
    seen,        \* reaper: the revision its first sweep saw stuck (99 = none)
    ticked,      \* reaper: a sweep interval elapsed since that first sweep
    view,        \* client: [busy, pending, turn]
    stopReq,     \* client: 0, or the turn id its in-flight Stop names
    outcome,     \* turn -> its terminal outcome (None while not ended)
    resumes,     \* turn -> how many resume prompts were admitted for it
    askOpen,     \* ghost: an ask agentd projected is unanswered and unresolved
    ansWait,     \* ghost: turn whose recovered ask was answered and whose resume is owed (0 = none)
    killLive,    \* witness: a system interrupt executed while the harness held a live ask
    staleStop,   \* witness: a user interrupt stopped a turn other than the one it named
    dupOutcome,  \* witness: a turn was assigned a second outcome
    nextTurn, prompts, asks, restarts, drops

vars == <<hs, registering, reg, tailOpen, parts, inflight, busy, pending,
          durable, recTurn, rev, genChanged, answerDue, infraDue, infraFor,
          engagedAfter, seen, ticked, view, stopReq, outcome, resumes, askOpen,
          ansWait, killLive, staleStop, dupOutcome, nextTurn, prompts, asks,
          restarts, drops>>

NoSeen == 99
MaxRev == 2 * MaxTurns + 3 * MaxAsks + MaxRestarts + MaxDrops + 2

StateConstraint ==
    /\ nextTurn <= MaxTurns /\ prompts <= MaxPrompts /\ asks <= MaxAsks
    /\ restarts <= MaxRestarts /\ drops <= MaxDrops

TypeOK ==
    /\ hs \in {"idle", "gen", "ask"}
    /\ registering \in BOOLEAN /\ reg \in BOOLEAN /\ tailOpen \in BOOLEAN
    /\ parts \in BOOLEAN /\ inflight \in 0..MaxTurns /\ busy \in BOOLEAN
    /\ pending \in BOOLEAN
    /\ durable \in {"none", "live", "recovered", "answered"}
    /\ recTurn \in 0..MaxTurns /\ rev \in 0..MaxRev
    /\ genChanged \in BOOLEAN /\ answerDue \in BOOLEAN
    /\ infraDue \in BOOLEAN /\ infraFor \in 0..MaxTurns
    /\ engagedAfter \in 0..MaxTurns
    /\ seen \in {NoSeen} \cup 0..MaxRev /\ ticked \in BOOLEAN
    /\ view \in [busy: BOOLEAN, pending: BOOLEAN, turn: 0..MaxTurns]
    /\ stopReq \in 0..MaxTurns
    /\ outcome \in [Turns -> Outcomes \cup {None}]
    /\ resumes \in [Turns -> 0..2]
    /\ askOpen \in BOOLEAN /\ ansWait \in 0..MaxTurns
    /\ killLive \in BOOLEAN /\ staleStop \in BOOLEAN /\ dupOutcome \in BOOLEAN

-------------------------------------------------------------------------------
(* Assign turn t its terminal outcome (the interrupt ledger and the harness *)
(* record decide o; exactly one per turn).                                  *)
SetOutcome(t, o) ==
    /\ outcome' = [outcome EXCEPT ![t] = o]
    /\ dupOutcome' = (dupOutcome \/ outcome[t] /= None)

(* A new turn starts: a user prompt or an admitted resume prompt.           *)
StartTurn ==
    /\ nextTurn < MaxTurns
    /\ nextTurn' = nextTurn + 1
    /\ inflight' = nextTurn + 1
    /\ hs' = "gen" /\ busy' = TRUE /\ parts' = FALSE
    /\ tailOpen' = FALSE   \* the new assistant message is the transcript tail
    /\ rev' = rev + 1

(* A resume prompt is admitted and starts its turn. At the turn-id bound the *)
(* admission is still counted, but the resumed turn lies beyond the bound   *)
(* and is not explored. This keeps liveness from being an artifact of the  *)
(* bound.                                                                    *)
BoundedStart ==
    IF nextTurn < MaxTurns THEN StartTurn
    ELSE UNCHANGED <<nextTurn, inflight, hs, busy, parts, tailOpen, rev>>

Prompt ==
    /\ hs = "idle" /\ ~busy /\ ~pending /\ ~genChanged
    /\ ~answerDue /\ durable /= "answered" /\ ~infraDue
    /\ prompts < MaxPrompts
    /\ StartTurn
    /\ prompts' = prompts + 1
    /\ UNCHANGED <<registering, reg, pending, durable, recTurn,
                   genChanged, answerDue, infraDue, infraFor, engagedAfter,
                   seen, ticked, view, stopReq, outcome, resumes, askOpen,
                   ansWait, killLive, staleStop, dupOutcome, asks, restarts,
                   drops>>

Content ==
    /\ hs = "gen" /\ ~parts
    /\ parts' = TRUE
    /\ UNCHANGED <<hs, registering, reg, tailOpen, inflight, busy, pending,
                   durable, recTurn, rev, genChanged, answerDue, infraDue,
                   infraFor, engagedAfter, seen, ticked, view, stopReq, outcome,
                   resumes, askOpen, ansWait, killLive, staleStop, dupOutcome,
                   nextTurn, prompts, asks, restarts, drops>>

(* The question tool part starts running (agentd projects the part start).  *)
ToolStart ==
    /\ hs = "gen" /\ asks < MaxAsks
    /\ hs' = "ask" /\ registering' = TRUE /\ tailOpen' = TRUE
    /\ rev' = rev + 1
    /\ asks' = asks + 1
    /\ UNCHANGED <<reg, parts, inflight, busy, pending, durable, recTurn,
                   genChanged, answerDue, infraDue, infraFor, engagedAfter,
                   seen, ticked, view, stopReq, outcome, resumes, askOpen,
                   ansWait, killLive, staleStop, dupOutcome, nextTurn, prompts,
                   restarts, drops>>

(* The harness registers the ask; agentd projects it and persists it (C1).  *)
Register ==
    /\ registering
    /\ registering' = FALSE /\ reg' = TRUE
    /\ pending' = TRUE /\ durable' = "live" /\ askOpen' = TRUE
    /\ rev' = rev + 1
    /\ UNCHANGED <<hs, tailOpen, parts, inflight, busy, recTurn, genChanged,
                   answerDue, infraDue, infraFor, engagedAfter, seen, ticked,
                   view, stopReq, outcome, resumes, ansWait, killLive,
                   staleStop, dupOutcome, nextTurn, prompts, asks, restarts,
                   drops>>

(* The provider ends the step.                                               *)
Finish ==
    /\ hs = "gen" /\ inflight /= 0
    /\ \E o \in IF parts THEN {"completed", "provider_error"}
                         ELSE {"empty_completion", "provider_error"} :
          SetOutcome(inflight, o)
    /\ hs' = "idle" /\ busy' = FALSE /\ inflight' = 0
    /\ rev' = rev + 1
    /\ UNCHANGED <<registering, reg, tailOpen, parts, pending, durable, recTurn,
                   genChanged, answerDue, infraDue, infraFor, engagedAfter,
                   seen, ticked, view, stopReq, resumes, askOpen, ansWait,
                   killLive, staleStop, nextTurn, prompts, asks, restarts, drops>>

-------------------------------------------------------------------------------
(* THE CLIENT                                                                 *)

ClientSync ==
    /\ view /= [busy |-> busy, pending |-> pending, turn |-> inflight]
    /\ view' = [busy |-> busy, pending |-> pending, turn |-> inflight]
    /\ UNCHANGED <<hs, registering, reg, tailOpen, parts, inflight, busy,
                   pending, durable, recTurn, rev, genChanged, answerDue,
                   infraDue, infraFor, engagedAfter, seen, ticked, stopReq,
                   outcome, resumes, askOpen, ansWait, killLive, staleStop,
                   dupOutcome, nextTurn, prompts, asks, restarts, drops>>

(* Stop: names the turn the client saw (if_turn).                           *)
UserStop ==
    /\ view.busy /\ view.turn /= 0 /\ stopReq = 0
    /\ stopReq' = view.turn
    /\ UNCHANGED <<hs, registering, reg, tailOpen, parts, inflight, busy,
                   pending, durable, recTurn, rev, genChanged, answerDue,
                   infraDue, infraFor, engagedAfter, seen, ticked, view,
                   outcome, resumes, askOpen, ansWait, killLive, staleStop,
                   dupOutcome, nextTurn, prompts, asks, restarts, drops>>

(* Interrupt USER, under the session lock: execute iff inflight = if_turn.  *)
(* Executing it rejects a live ask (the user chose to stop instead).        *)
DeliverStop ==
    /\ stopReq /= 0
    /\ stopReq' = 0
    /\ IF inflight = stopReq /\ busy
         THEN /\ SetOutcome(inflight, "aborted_user")
              /\ staleStop' = (staleStop \/ inflight /= stopReq)
              /\ hs' = "idle" /\ registering' = FALSE /\ reg' = FALSE
              /\ tailOpen' = FALSE /\ busy' = FALSE /\ inflight' = 0
              /\ pending' = FALSE /\ durable' = "none" /\ askOpen' = FALSE
              /\ rev' = rev + 1
         ELSE UNCHANGED <<outcome, dupOutcome, staleStop, hs, registering, reg,
                          tailOpen, busy, inflight, pending, durable, askOpen, rev>>
    /\ UNCHANGED <<parts, recTurn, genChanged, answerDue, infraDue, infraFor,
                   engagedAfter, seen, ticked, view, resumes, ansWait, killLive,
                   nextTurn, prompts, asks, restarts, drops>>

(* The user answers an ask the client shows. A LIVE ask goes to the harness *)
(* (which must still hold it: a dropped ask's reply is refused). A RECOVERED *)
(* ask queues the answer-resume (C4).                                         *)
AnswerLive ==
    /\ view.pending /\ durable = "live" /\ reg
    /\ hs' = "gen" /\ reg' = FALSE /\ tailOpen' = FALSE
    /\ pending' = FALSE /\ durable' = "none" /\ askOpen' = FALSE
    /\ rev' = rev + 1
    /\ UNCHANGED <<registering, parts, inflight, busy, recTurn, genChanged,
                   answerDue, infraDue, infraFor, engagedAfter, seen, ticked,
                   view, stopReq, outcome, resumes, ansWait, killLive,
                   staleStop, dupOutcome, nextTurn, prompts, asks, restarts,
                   drops>>

AnswerRecovered ==
    /\ view.pending /\ durable = "recovered"
    /\ pending' = FALSE /\ askOpen' = FALSE
    /\ IF Amended
         THEN durable' = "answered" /\ answerDue' = FALSE   \* A2: durable until admitted
         ELSE durable' = "none" /\ answerDue' = TRUE        \* 0081 C1: row deleted on answer
    /\ engagedAfter' = recTurn
    /\ ansWait' = recTurn
    /\ rev' = rev + 1
    /\ UNCHANGED <<hs, registering, reg, tailOpen, parts, inflight, busy,
                   recTurn, genChanged, infraDue, infraFor, seen, ticked, view,
                   stopReq, outcome, resumes, killLive, staleStop, dupOutcome,
                   nextTurn, prompts, asks, restarts, drops>>

-------------------------------------------------------------------------------
(* RESTARTS AND THE HARNESS'S OWN LOSS                                       *)

(* Any harness generation change: env/credential reload, OOM, drain/        *)
(* restartGeneration, pod restart. The harness's memory is gone. agentd's   *)
(* in-memory state is gone too on a pod restart, which is the case that    *)
(* matters for the in-memory answer queue; the model keeps the stronger    *)
(* case and drops it on every generation change. The deferred-restart wait  *)
(* (C5) only delays this unfair action, so it does not change the space.   *)
Restart ==
    /\ restarts < MaxRestarts
    /\ restarts' = restarts + 1
    /\ hs' = "idle" /\ registering' = FALSE /\ reg' = FALSE
    /\ genChanged' = TRUE
    /\ answerDue' = FALSE
    /\ seen' = NoSeen /\ ticked' = FALSE
    /\ UNCHANGED <<tailOpen, parts, inflight, busy, pending, durable, recTurn,
                   rev, infraDue, infraFor, engagedAfter, view, stopReq,
                   outcome, resumes, askOpen, ansWait, killLive, staleStop,
                   dupOutcome, nextTurn, prompts, asks, drops>>

(* The harness drops a live ask WITHOUT a generation change agentd sees     *)
(* (an unnoticed crash-restart or an internal drop). Its turn hangs.        *)
RegistryDrop ==
    /\ reg /\ drops < MaxDrops
    /\ drops' = drops + 1
    /\ reg' = FALSE
    /\ UNCHANGED <<hs, registering, tailOpen, parts, inflight, busy, pending,
                   durable, recTurn, rev, genChanged, answerDue, infraDue,
                   infraFor, engagedAfter, seen, ticked, view, stopReq, outcome,
                   resumes, askOpen, ansWait, killLive, staleStop, dupOutcome,
                   nextTurn, prompts, asks, restarts>>

(* C2, agentd's reconcile on the generation change.                         *)
Reconcile ==
    /\ genChanged
    /\ genChanged' = FALSE
    /\ IF durable = "live"
         THEN \* the ask is recovered; the turn ends awaiting input
              /\ durable' = "recovered" /\ recTurn' = inflight
              /\ tailOpen' = FALSE
              /\ SetOutcome(inflight, "interrupted_awaiting_input")
              /\ busy' = FALSE /\ inflight' = 0
              /\ infraDue' = ~Amended          \* #1732 sees the cut too (G1); A1 excludes it
              /\ infraFor' = IF Amended THEN infraFor ELSE inflight
              /\ rev' = rev + 1
         ELSE IF inflight /= 0
         THEN \* a turn in flight with no durable ask: ABORTED_SYSTEM, #1732 resumes it
              /\ SetOutcome(inflight, "aborted_system")
              /\ busy' = FALSE /\ inflight' = 0
              /\ infraDue' = TRUE /\ infraFor' = inflight
              /\ tailOpen' = FALSE   \* the zombie sweep settles an orphaned running part
              /\ rev' = rev + 1
              /\ UNCHANGED <<durable, recTurn>>
         ELSE UNCHANGED <<durable, recTurn, tailOpen, outcome, dupOutcome, busy,
                          inflight, infraDue, infraFor, rev>>
    /\ UNCHANGED <<hs, registering, reg, parts, pending, answerDue,
                   engagedAfter, seen, ticked, view, stopReq, resumes, askOpen,
                   ansWait, killLive, staleStop, nextTurn, prompts, asks,
                   restarts, drops>>

(* #1732: one re-prompt of a cut turn, skipped if the user re-engaged.      *)
InfraResume ==
    /\ infraDue /\ hs = "idle" /\ ~busy /\ ~genChanged
    /\ infraDue' = FALSE
    /\ IF engagedAfter = infraFor
         THEN UNCHANGED <<nextTurn, inflight, hs, busy, parts, tailOpen, rev, resumes>>
         ELSE /\ resumes' = [resumes EXCEPT ![infraFor] = @ + 1]
              /\ BoundedStart
    /\ UNCHANGED <<registering, reg, pending, durable, recTurn,
                   genChanged, answerDue, infraFor, engagedAfter, seen, ticked,
                   view, stopReq, outcome, askOpen, ansWait, killLive,
                   staleStop, dupOutcome, prompts, asks, restarts, drops>>

(* C4: the answer-resume prompt is admitted (inbox id msg_answer_<id>; a    *)
(* re-drive of the same id is deduped, so admission is the one effect).     *)
AnswerResume ==
    /\ IF Amended THEN durable = "answered" ELSE answerDue
    /\ hs = "idle" /\ ~busy /\ ~genChanged
    /\ BoundedStart
    /\ resumes' = [resumes EXCEPT ![ansWait] = @ + 1]
    /\ answerDue' = FALSE
    /\ durable' = IF Amended THEN "none" ELSE durable
    /\ ansWait' = 0
    /\ UNCHANGED <<registering, reg, pending, recTurn, genChanged,
                   infraDue, infraFor, engagedAfter, seen, ticked, view,
                   stopReq, outcome, askOpen, killLive, staleStop, dupOutcome,
                   prompts, asks, restarts, drops>>

-------------------------------------------------------------------------------
(* C3, THE LOST-INPUT REAPER                                                  *)

(* as_designed: BUSY, tail is a running ask part, neither the live registry *)
(* nor the durable store holds the ask. A3 widens it to a durable ask that *)
(* the live registry lost.                                                  *)
StuckCond ==
    /\ busy /\ tailOpen /\ ~reg /\ ~genChanged
    /\ IF Amended THEN durable \in {"none", "live"} ELSE durable = "none" /\ ~pending

Tick ==
    /\ seen /= NoSeen /\ ~ticked /\ ~registering
    /\ ticked' = TRUE
    /\ UNCHANGED <<hs, registering, reg, tailOpen, parts, inflight, busy,
                   pending, durable, recTurn, rev, genChanged, answerDue,
                   infraDue, infraFor, engagedAfter, seen, view, stopReq,
                   outcome, resumes, askOpen, ansWait, killLive, staleStop,
                   dupOutcome, nextTurn, prompts, asks, restarts, drops>>

(* The interrupt's precondition, evaluated under the session lock with a   *)
(* live registry read.                                                       *)
StuckPrecondition(ifRev) ==
    /\ rev = ifRev /\ busy /\ ~reg /\ tailOpen
    /\ IF Amended THEN TRUE ELSE ~pending

(* A sweep: reset when the state is not stuck; first sighting; re-sighting  *)
(* at a new revision restarts the clock; a re-sighting at the SAME revision *)
(* after a sweep interval issues SYSTEM_STUCK_INPUT(if_rev = seen) and      *)
(* re-presents the tail tool's question as recovered.                       *)
Sweep ==
    \/ /\ ~StuckCond /\ seen /= NoSeen
       /\ seen' = NoSeen /\ ticked' = FALSE
       /\ UNCHANGED <<hs, registering, reg, tailOpen, inflight, busy, pending,
                      durable, recTurn, rev, outcome, dupOutcome, askOpen,
                      killLive>>
    \/ /\ StuckCond /\ (seen = NoSeen \/ (seen /= rev))
       /\ seen' = rev /\ ticked' = FALSE
       /\ UNCHANGED <<hs, registering, reg, tailOpen, inflight, busy, pending,
                      durable, recTurn, rev, outcome, dupOutcome, askOpen,
                      killLive>>
    \/ /\ StuckCond /\ seen = rev /\ ticked
       /\ seen' = NoSeen /\ ticked' = FALSE
       /\ IF StuckPrecondition(seen)
            THEN /\ killLive' = (killLive \/ (hs = "ask" /\ (reg \/ registering)))
                 /\ SetOutcome(inflight, "interrupted_awaiting_input")
                 /\ hs' = "idle" /\ registering' = FALSE /\ tailOpen' = FALSE
                 /\ busy' = FALSE /\ inflight' = 0
                 /\ pending' = TRUE /\ durable' = "recovered" /\ recTurn' = inflight
                 /\ askOpen' = TRUE
                 /\ rev' = rev + 1
                 /\ UNCHANGED reg
            ELSE UNCHANGED <<hs, registering, reg, tailOpen, inflight, busy,
                             pending, durable, recTurn, rev, outcome,
                             dupOutcome, askOpen, killLive>>
    /\ UNCHANGED <<parts, genChanged, answerDue, infraDue, infraFor,
                   engagedAfter, view, stopReq, resumes, ansWait, staleStop,
                   nextTurn, prompts, asks, restarts, drops>>

-------------------------------------------------------------------------------
Next ==
    \/ Prompt \/ Content \/ ToolStart \/ Register \/ Finish
    \/ ClientSync \/ UserStop \/ DeliverStop \/ AnswerLive \/ AnswerRecovered
    \/ Restart \/ RegistryDrop \/ Reconcile \/ InfraResume \/ AnswerResume
    \/ Tick \/ Sweep

Init ==
    /\ hs = "idle" /\ registering = FALSE /\ reg = FALSE /\ tailOpen = FALSE
    /\ parts = FALSE /\ inflight = 0 /\ busy = FALSE /\ pending = FALSE
    /\ durable = "none" /\ recTurn = 0 /\ rev = 0
    /\ genChanged = FALSE /\ answerDue = FALSE
    /\ infraDue = FALSE /\ infraFor = 0 /\ engagedAfter = 0
    /\ seen = NoSeen /\ ticked = FALSE
    /\ view = [busy |-> FALSE, pending |-> FALSE, turn |-> 0]
    /\ stopReq = 0
    /\ outcome = [t \in Turns |-> None]
    /\ resumes = [t \in Turns |-> 0]
    /\ askOpen = FALSE /\ ansWait = 0
    /\ killLive = FALSE /\ staleStop = FALSE /\ dupOutcome = FALSE
    /\ nextTurn = 0 /\ prompts = 0 /\ asks = 0 /\ restarts = 0 /\ drops = 0

(* Fairness covers the system's own progress only: the harness registers   *)
(* and ends steps, and agentd reconciles, sweeps, waits out the sweep       *)
(* interval, and admits resumes. The user, the client, restarts and drops   *)
(* stay unfair. A Stop already sent is eventually delivered.                *)
Spec == Init /\ [][Next]_vars
        /\ WF_vars(Register) /\ WF_vars(Finish) /\ WF_vars(Reconcile)
        /\ WF_vars(Sweep) /\ WF_vars(Tick) /\ WF_vars(InfraResume)
        /\ WF_vars(AnswerResume) /\ WF_vars(DeliverStop)

-------------------------------------------------------------------------------
(* 0081's INVARIANTS                                                         *)

(* I-A1: no system interrupt executes while the harness holds a live ask.  *)
(* (The "answer or step landed after if_rev" half is the rev = if_rev       *)
(* conjunct of StuckPrecondition: an execution with a stale if_rev is       *)
(* refused by construction, so no separate witness is needed.)              *)
NoAbortOfLiveInput == ~killLive

(* I-A2: a user interrupt never stops a turn other than its if_turn.       *)
NoStaleUserAbort == ~staleStop

(* I-B1: every ended turn carries exactly one outcome; EMPTY_COMPLETION     *)
(* only with no content (the abort and error cases take their own outcome  *)
(* from the ledger and the harness record, so they never reach the empty   *)
(* arm: SetOutcome's callers are the only writers).                         *)
OutcomeFidelity ==
    /\ ~dupOutcome
    /\ \A t \in 1..nextTurn : t /= inflight => outcome[t] /= None

(* I-C1: an unanswered ask is always pending, recovered, or resolved, and  *)
(* never silently dropped. (An answered recovered ask is tracked by L-C2.) *)
InputNeverSilentlyLost ==
    askOpen => (pending /\ durable \in {"live", "recovered"})

(* Mine: no turn is resumed twice: #1732 and the answer-resume never both  *)
(* fire for one turn.                                                       *)
NoDoubleResume == \A t \in Turns : resumes[t] <= 1

(* LIVENESS                                                                  *)

(* L-C2: answering a recovered ask eventually resumes its turn.            *)
(* ("Exactly once" = this plus NoDoubleResume.)                             *)
RecoveredInputProgress ==
    \A t \in Turns : (ansWait = t) ~> (resumes[t] >= 1)

(* Mine: an open ask eventually becomes answerable, live in the harness or *)
(* recovered (or is resolved). No ask is stuck shown-but-unanswerable.      *)
AskBecomesAnswerable ==
    askOpen ~> (~askOpen \/ (durable = "live" /\ reg) \/ durable = "recovered")

(* Mine: the session never stays BUSY with nothing running.                 *)
NoStuckBusy == []<>(~busy \/ hs = "gen" \/ (hs = "ask" /\ (reg \/ registering)))

=============================================================================
