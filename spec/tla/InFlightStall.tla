---------------------------- MODULE InFlightStall ----------------------------
(***************************************************************************
 * The in-flight stall watchdog (#2761; cmd/workspace-agentd/sessionstate/
 * inflight_watchdog.go).
 *
 * The 2026-12-31 incident (a pi session): a turn went in flight and never
 * resolved. Every message the user queued behind it stayed blocked (the
 * outbox's blockedByInFlight, the ledger's LEDGERED row), and the #2045
 * admission canary never fired because a blocked delivery never attempts.
 * The wedge lasted until the user pressed Stop.
 *
 * THE PROTOCOL:
 *   - Two signals declare an in-flight turn a wedge suspect:
 *       event_silence       the harness emitted nothing for Bound ticks;
 *       blocked_starvation  a delivery has been blocked behind the turn
 *                           for Bound ticks AND the turn made no progress
 *                           for Bound ticks (a child that only emits
 *                           status heartbeats is never silent).
 *   - The recovery ladder, interrupt first: the abort LANDS (the turn
 *     ends, the queue drains), is a NO-OP (the harness answers but the
 *     turn stays wedged), or FAILS (an error). A no-op or failed abort
 *     escalates to the supervised restart, which always ends the turn.
 *   - The stop hold: every user Stop and every watchdog stop (a landed or
 *     no-op abort, and the escalation that cuts the turn) holds auto-resume
 *     off. A new send clears it (the user re-engaged — stop_intent.go).
 *     The #1732 auto-resume re-prompts a turn the restart cut unless the
 *     hold is on.
 *
 * PROPERTIES:
 *   QueueDrains             liveness: a blocked delivery is eventually
 *                           admitted. Born-red: NEG_NoStallWatchdog (no
 *                           watchdog — the incident) and NEG_SilenceOnly
 *                           (only the silence signal: a heartbeating wedge
 *                           starves the queue forever).
 *   NeverResumeStoppedTurn  safety: auto-resume never re-prompts a turn
 *                           that was stopped (by the user or the watchdog)
 *                           with no send since. Born-red:
 *                           NEG_WatchdogStopNoHold (the watchdog's stop
 *                           does not hold auto-resume: the restart's cut
 *                           turn is re-prompted — the wedge resumed).
 *
 * MODELING CHOICES:
 *   - One session. Time is a Tick that ages three capped clocks (event
 *     silence, progress silence, oldest blocked delivery); a cap at
 *     Bound + 1 keeps the space finite (only "past the bound" matters).
 *   - A healthy turn eventually finishes (weak fairness): a turn that
 *     makes progress forever while a message waits is a legitimately long
 *     turn, not this model's question. A wedged turn never finishes.
 *   - Restarts other than the watchdog's escalation (OOM, deploy) are out
 *     of scope: their resume semantics are #1732's, unchanged here.
 *   - Ladder pacing (the abort grace, the 30-minute storm guard) is
 *     abstracted to ordering: escalation follows a non-landing abort.
 ***************************************************************************)
EXTENDS Naturals

CONSTANTS
    Bound,        \* the stall/starvation bound, in ticks
    MaxSends,     \* user sends per run
    MaxWedges,    \* turns that wedge per run
    MaxStops,     \* user Stops per run
    Watchdog,     \* TRUE: the watchdog runs (FALSE: NEG_NoStallWatchdog)
    Starvation,   \* TRUE: the starvation signal is armed (FALSE: NEG_SilenceOnly)
    HoldOnWatchdogStop \* TRUE: a watchdog stop holds auto-resume (FALSE: NEG_WatchdogStopNoHold)

Cap == Bound + 1
Inc(x) == IF x < Cap THEN x + 1 ELSE Cap

VARIABLES
    turn,       \* "none" | "live" | "wedged"
    hb,         \* the wedged child still emits status heartbeats
    silence,    \* ticks since the last harness event
    noProgress, \* ticks since the last progress event
    queue,      \* deliveries blocked behind the turn
    age,        \* ticks the oldest blocked delivery has waited
    ladder,     \* "none" | "aborted" (no-op or failed abort: escalation due)
    hold,       \* the stop hold (auto-resume off)
    stopped,    \* the current turn was stopped with no send since
    cut,        \* a restart cut the turn: #1732 owes a resume decision
    cutStopped, \* the cut turn was stopped with no send since
    resumedStopped, \* auto-resume re-prompted a stopped turn (the violation)
    sends, wedges, stops

vars == << turn, hb, silence, noProgress, queue, age, ladder, hold, stopped,
           cut, cutStopped, resumedStopped, sends, wedges, stops >>

InFlight == turn # "none"
SilenceSignal == silence > Bound
StarveSignal == Starvation /\ queue > 0 /\ age > Bound /\ noProgress > Bound
Signal == InFlight /\ (SilenceSignal \/ StarveSignal)

Init ==
    /\ turn = "none" /\ hb = FALSE
    /\ silence = 0 /\ noProgress = 0
    /\ queue = 0 /\ age = 0
    /\ ladder = "none"
    /\ hold = FALSE /\ stopped = FALSE
    /\ cut = FALSE /\ cutStopped = FALSE
    /\ resumedStopped = FALSE
    /\ sends = 0 /\ wedges = 0 /\ stops = 0

\* A new turn starts: clocks reset, the ladder re-arms.
StartTurn ==
    /\ turn' = "live" /\ hb' = FALSE
    /\ silence' = 0 /\ noProgress' = 0 /\ ladder' = "none"

\* The user sends: blocked behind an in-flight turn (or queued for the
\* idle session). A new send clears the stop hold (re-engagement).
Send ==
    /\ sends < MaxSends
    /\ sends' = sends + 1
    /\ queue' = queue + 1
    /\ age' = IF queue = 0 THEN 0 ELSE age
    /\ hold' = FALSE /\ stopped' = FALSE /\ cutStopped' = FALSE
    /\ UNCHANGED << turn, hb, silence, noProgress, ladder, cut,
                    resumedStopped, wedges, stops >>

\* The idle session admits the oldest blocked delivery; it starts a turn.
Admit ==
    /\ turn = "none" /\ ~cut /\ queue > 0
    /\ queue' = queue - 1
    /\ age' = 0
    /\ StartTurn
    /\ stopped' = FALSE
    /\ UNCHANGED << hold, cut, cutStopped, resumedStopped, sends, wedges, stops >>

\* A healthy turn makes progress.
Progress ==
    /\ turn = "live"
    /\ silence' = 0 /\ noProgress' = 0
    /\ UNCHANGED << turn, hb, queue, age, ladder, hold, stopped, cut, cutStopped,
                    resumedStopped, sends, wedges, stops >>

\* A healthy turn finishes.
Finish ==
    /\ turn = "live"
    /\ turn' = "none"
    /\ ladder' = "none"
    /\ UNCHANGED << hb, silence, noProgress, queue, age, hold, stopped, cut, cutStopped,
                    resumedStopped, sends, wedges, stops >>

\* The turn wedges; the child may keep emitting status heartbeats.
Wedge ==
    /\ turn = "live" /\ wedges < MaxWedges
    /\ wedges' = wedges + 1
    /\ turn' = "wedged"
    /\ hb' \in BOOLEAN
    /\ UNCHANGED << silence, noProgress, queue, age, ladder, hold, stopped, cut, cutStopped,
                    resumedStopped, sends, stops >>

\* Time passes. A heartbeating wedge resets the event clock only.
Tick ==
    /\ silence' = IF turn = "wedged" /\ hb THEN 0 ELSE Inc(silence)
    /\ noProgress' = Inc(noProgress)
    /\ age' = IF queue > 0 THEN Inc(age) ELSE 0
    /\ UNCHANGED << turn, hb, queue, ladder, hold, stopped, cut, cutStopped,
                    resumedStopped, sends, wedges, stops >>

\* The user's Stop: the abort lands, or (the wedge) it does not.
UserStop ==
    /\ InFlight /\ stops < MaxStops
    /\ stops' = stops + 1
    /\ hold' = TRUE /\ stopped' = TRUE
    /\ \/ turn' = "none" /\ ladder' = "none"
       \/ UNCHANGED << turn, ladder >>
    /\ UNCHANGED << hb, silence, noProgress, queue, age, cut, cutStopped,
                    resumedStopped, sends, wedges >>

WatchdogStopHold == IF HoldOnWatchdogStop THEN TRUE ELSE hold

\* The ladder's first rung: interrupt.
AbortLands ==
    /\ Watchdog /\ Signal /\ ladder = "none"
    /\ turn' = "none"
    /\ hold' = WatchdogStopHold /\ stopped' = TRUE
    /\ UNCHANGED << hb, silence, noProgress, queue, age, ladder, cut, cutStopped,
                    resumedStopped, sends, wedges, stops >>

AbortNoop ==
    /\ Watchdog /\ Signal /\ ladder = "none"
    /\ ladder' = "aborted"
    /\ hold' = WatchdogStopHold /\ stopped' = TRUE
    /\ UNCHANGED << turn, hb, silence, noProgress, queue, age, cut, cutStopped,
                    resumedStopped, sends, wedges, stops >>

AbortFails ==
    /\ Watchdog /\ Signal /\ ladder = "none"
    /\ ladder' = "aborted"
    /\ UNCHANGED << turn, hb, silence, noProgress, queue, age, hold, stopped, cut, cutStopped,
                    resumedStopped, sends, wedges, stops >>

\* The second rung: the supervised restart ends the turn; it re-stamps the
\* stop hold (a send since the abort cleared it) — the cut turn was stopped.
Escalate ==
    /\ Watchdog /\ InFlight /\ ladder = "aborted"
    /\ turn' = "none" /\ ladder' = "none"
    /\ cut' = TRUE
    /\ hold' = WatchdogStopHold
    /\ cutStopped' = TRUE
    /\ stopped' = FALSE
    /\ UNCHANGED << hb, silence, noProgress, queue, age, resumedStopped, sends, wedges, stops >>

\* #1732: the cut turn is re-prompted unless the stop hold is on.
AutoResume ==
    /\ cut /\ ~hold
    /\ cut' = FALSE
    /\ resumedStopped' = (resumedStopped \/ cutStopped)
    /\ cutStopped' = FALSE
    /\ StartTurn
    /\ stopped' = FALSE
    /\ UNCHANGED << queue, age, hold, sends, wedges, stops >>

ResumeSuppressed ==
    /\ cut /\ hold
    /\ cut' = FALSE /\ cutStopped' = FALSE
    /\ UNCHANGED << turn, hb, silence, noProgress, queue, age, ladder, hold, stopped,
                    resumedStopped, sends, wedges, stops >>

Watch == AbortLands \/ AbortNoop \/ AbortFails

Next ==
    \/ Send \/ Admit \/ Progress \/ Finish \/ Wedge \/ Tick \/ UserStop
    \/ Watch \/ Escalate \/ AutoResume \/ ResumeSuppressed

Spec ==
    /\ Init /\ [][Next]_vars
    /\ WF_vars(Tick)
    /\ WF_vars(Admit)
    /\ WF_vars(Finish)
    /\ WF_vars(Watch)
    /\ WF_vars(Escalate)
    /\ WF_vars(AutoResume)
    /\ WF_vars(ResumeSuppressed)

StateConstraint == sends <= MaxSends /\ wedges <= MaxWedges /\ stops <= MaxStops

TypeOK ==
    /\ turn \in {"none", "live", "wedged"}
    /\ hb \in BOOLEAN
    /\ silence \in 0..Cap /\ noProgress \in 0..Cap /\ age \in 0..Cap
    /\ queue \in 0..MaxSends
    /\ ladder \in {"none", "aborted"}
    /\ {hold, stopped, cut, cutStopped, resumedStopped} \subseteq BOOLEAN

NeverResumeStoppedTurn == ~resumedStopped

QueueDrains == (queue > 0) ~> (queue = 0)
=============================================================================
