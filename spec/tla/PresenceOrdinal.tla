---------------------------- MODULE PresenceOrdinal ----------------------------
(***************************************************************************
 * A TLA+ model of the presence ordinals (reaction_seq / turn_seq) and the
 * boot re-derivation window (tsk-windy-magnet-pearls, 2026-12-29).
 *
 * THE FAILURE IT RETIRES: the boot re-derivation recounted a session's
 * WHOLE history to anchor the ordinals on absolute totals, under a
 * 2000-message page budget; an unproven count kept the row UNKNOWN until
 * agentd restarted, and the API's recovery banner read that one row as a
 * permanent workspace fault. The fix (cmd/workspace-agentd/sessionstate/
 * presence_ordinal.go):
 *
 *   - the ordinals are timestamp-based, Lamport-style: every update —
 *     each live harness event AND the boot derivation — is
 *         new = max(prev + 1, ts)
 *     Plain max(prev, ts) STALLS once the published value runs ahead of
 *     the clock (a skewed-ahead timestamp, then real events with smaller
 *     timestamps never move it);
 *   - the boot derivation reads only the store's newest page (its newest
 *     timestamp, `tail` here — which can be ANY value: clocks skew, a
 *     node move, a revert removes the newest messages) and lifts the
 *     durable high-water mark (the last PUBLISHED value,
 *     presence-ordinals.json) — never derives from the tail alone;
 *   - a failed tail read keeps the row unknown (never idle on a read
 *     error), retried; after Bound failures the row degrades to the
 *     fold's store-attested state with a conservative ordinal step.
 *
 * Abstractions: ONE session and ONE ordinal (reaction_seq and turn_seq
 * follow the same rule — turn ends are the events of the second); the
 * publication is synchronous with each fold step (the publisher's dirty
 * flush; `pub` is the consumers' value AND the durable high-water mark —
 * the PVC survives the restart; a wiped PVC is the documented lost-state
 * case, outside this model); timestamps are drawn freely from 0..MaxTs
 * (0 = the store carries no clock / an empty session); the store's live
 * registry verdict (storeBusy) is fixed per run.
 *
 * The constants select the code under check: Rule = "lamport",
 * FloorOnBoot = TRUE, IdleOnError = FALSE is the fix (MC_PresenceOrdinal
 * .cfg). Each NEG_*.cfg removes ONE defense and must keep FAILING:
 *   NEG_OrdinalPlainMax           Rule = "plainmax"     ActivityAlwaysAdvances
 *   NEG_OrdinalDecreasesOnRestart FloorOnBoot = FALSE   PublishedNeverDecreases
 *   NEG_IdleOnReadError           IdleOnError = TRUE    NoIdleOnReadError
 ***************************************************************************)
EXTENDS Naturals

CONSTANTS
    MaxTs,        \* the timestamp domain 0..MaxTs
    MaxEvents,    \* live harness events per run
    MaxBoots,     \* agentd restarts per run
    Bound,        \* failed tail reads before the degrade
    Rule,         \* "lamport" (the fix) | "plainmax" (the stall)
    FloorOnBoot,  \* TRUE: the boot floors on the high-water mark
    IdleOnError   \* FALSE: a read error keeps the row unknown

VARIABLES
    up,         \* agentd is running
    ord,        \* the fold's in-memory ordinal (lost on a crash)
    pub,        \* the last PUBLISHED ordinal = the durable high-water mark
    tail,       \* the store's newest timestamp (what the one-page read sees)
    phase,      \* "live" | "rederive" (the boot window)
    st,         \* the published state: "unknown" | "idle" | "busy"
    fails,      \* failed tail reads in this boot window
    readOk,     \* a tail read succeeded in this boot window
    storeBusy,  \* the store's live-registry verdict (fixed per run)
    ev,         \* live events so far
    boots       \* restarts so far

vars == <<up, ord, pub, tail, phase, st, fails, readOk, storeBusy, ev, boots>>

Ts == 0..MaxTs

Max(a, b) == IF a >= b THEN a ELSE b

\* The ordinal update rule (presence_ordinal.go lamportOrdinal).
Upd(prev, ts) ==
    IF Rule = "lamport" THEN Max(prev + 1, ts) ELSE Max(prev, ts)

Attested == IF storeBusy THEN "busy" ELSE "idle"

TypeOK ==
    /\ up \in BOOLEAN
    /\ ord \in Nat
    /\ pub \in Nat
    /\ tail \in Ts
    /\ phase \in {"live", "rederive"}
    /\ st \in {"unknown", "idle", "busy"}
    /\ fails \in 0..Bound
    /\ readOk \in BOOLEAN
    /\ storeBusy \in BOOLEAN
    /\ ev \in 0..MaxEvents
    /\ boots \in 0..MaxBoots

Init ==
    /\ up = TRUE
    /\ ord = 0
    /\ pub = 0
    /\ tail = 0
    /\ phase = "live"
    /\ st = "idle"
    /\ fails = 0
    /\ readOk = TRUE
    /\ storeBusy \in BOOLEAN
    /\ ev = 0
    /\ boots = 0

\* A live harness event (a TOOL part / a turn end) stamped ts — any value
\* (skew both ways, same-ms ties). The store records it; the fold steps
\* the ordinal and the row publishes it (in the boot window too: the fold
\* accepts events while the row is still unknown).
LiveEvent(ts) ==
    /\ up /\ ev < MaxEvents
    /\ ord' = Upd(ord, ts)
    /\ pub' = ord'
    /\ tail' = ts
    /\ ev' = ev + 1
    /\ UNCHANGED <<up, phase, st, fails, readOk, storeBusy, boots>>

\* A revert/undo (or a restored store) removes the newest messages: the
\* store's newest timestamp goes DOWN. The ordinals are untouched.
Revert(ts) ==
    /\ ts < tail
    /\ tail' = ts
    /\ UNCHANGED <<up, ord, pub, phase, st, fails, readOk, storeBusy, ev, boots>>

\* agentd dies: the in-memory ordinal is lost; the high-water survives.
Crash ==
    /\ up /\ boots < MaxBoots
    /\ up' = FALSE
    /\ ord' = 0
    /\ UNCHANGED <<pub, tail, phase, st, fails, readOk, storeBusy, ev, boots>>

\* agentd boots: the reseed floors the ordinal (or not — the NEG) and the
\* row publishes UNKNOWN carrying the floor (the boot rule).
Boot ==
    /\ ~up
    /\ up' = TRUE
    /\ ord' = IF FloorOnBoot THEN pub ELSE 0
    /\ pub' = ord'
    /\ phase' = "rederive"
    /\ st' = "unknown"
    /\ fails' = 0
    /\ readOk' = FALSE
    /\ boots' = boots + 1
    /\ UNCHANGED <<tail, storeBusy, ev>>

\* The one-page tail read succeeds: an empty tail (ts 0) leaves the
\* floor; any evidence is an update by the same rule.
ReadOk ==
    /\ up /\ phase = "rederive"
    /\ ord' = IF tail = 0 THEN ord ELSE Upd(ord, tail)
    /\ pub' = ord'
    /\ phase' = "live"
    /\ st' = Attested
    /\ readOk' = TRUE
    /\ UNCHANGED <<up, tail, fails, storeBusy, ev, boots>>

\* The tail read fails (harness down, timeout, 5xx): the row stays
\* unknown, retried — or (the NEG) publishes the fold's state at once.
ReadErr ==
    /\ up /\ phase = "rederive" /\ fails < Bound
    /\ fails' = fails + 1
    /\ IF IdleOnError
         THEN /\ phase' = "live" /\ st' = Attested
         ELSE /\ UNCHANGED <<phase, st>>
    /\ UNCHANGED <<up, ord, pub, tail, readOk, storeBusy, ev, boots>>

\* The failed-read bound: degrade to the fold's store-attested state with
\* a conservative (false-high) ordinal step — never a permanent unknown.
Degrade ==
    /\ up /\ phase = "rederive" /\ fails >= Bound
    /\ ord' = Upd(ord, 0)
    /\ pub' = ord'
    /\ phase' = "live"
    /\ st' = Attested
    /\ UNCHANGED <<up, tail, fails, readOk, storeBusy, ev, boots>>

Rederive == ReadOk \/ ReadErr \/ Degrade

\* The bounded run's end (events and restarts spent): an explicit
\* stutter, so TLC reads the exhausted bound as termination, not deadlock.
Done ==
    /\ ev = MaxEvents /\ boots = MaxBoots /\ up /\ phase = "live"
    /\ UNCHANGED vars

Next ==
    \/ \E ts \in Ts : LiveEvent(ts)
    \/ \E ts \in Ts : Revert(ts)
    \/ Crash
    \/ Boot
    \/ Rederive
    \/ Done

Spec == Init /\ [][Next]_vars /\ WF_vars(Rederive) /\ WF_vars(Boot)

\* Every action is bounded by the constants (MaxEvents, MaxBoots, Bound,
\* the Ts domain); the constraint is the lane's mandatory bound and
\* prunes nothing.
StateConstraint == ev <= MaxEvents /\ boots <= MaxBoots

-----------------------------------------------------------------------------
(* Safety *)

\* The consumers' monotonicity: a published ordinal never decreases —
\* across live skew, reverts, AND restarts (the board's reaction rung
\* compares against a stamp-time anchor).
PublishedNeverDecreases == [][pub' >= pub]_vars

\* The progress rule: every live activity event strictly increases the
\* published ordinal, whatever its timestamp (skewed behind the
\* published value, or a same-ms tie). Plain max stalls here.
ActivityAlwaysAdvances == [][(ev' = ev + 1) => (pub' > pub)]_vars

\* Never idle on a read error: an idle publication after a boot is backed
\* by a successful tail read or by the expired failure bound (the
\* degrade publishes the store-attested state) — never by a failed read
\* inside the window.
NoIdleOnReadError ==
    (st = "idle" /\ boots > 0) => (readOk \/ fails >= Bound)

-----------------------------------------------------------------------------
(* Liveness *)

\* The boot window is bounded: a running agentd's unknown row always
\* leaves the window (a read, or the degrade) — never a permanent unknown.
BootWindowBounded == (up /\ phase = "rederive") ~> (phase = "live" \/ ~up)

=============================================================================
