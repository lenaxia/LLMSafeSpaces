--------------------------- MODULE StaleLeaseReap ---------------------------
(***************************************************************************
 * The stale-lease chain reconcile (pkg/board/resume_reconcile.go) against a
 * concurrent nudge response (board_heartbeat): the reap/heartbeat race of
 * the 2026-12-30 restart incident (tsk-solvent-sunrise-verifies).
 *
 * THE INCIDENT: the workspace restart cut a worker's turn; the boot presence
 * republish marked it idle, so the session showed no working presence and
 * was not in the live set. 12:54:20 the lease nudge; 12:54:24 the worker's
 * heartbeat 200 extended:true (lease -> 13:04); 12:54:31 "stale lease
 * reaped — the owning session shows no live-process evidence". The worker
 * was alive and had just said so.
 *
 * The reap is NOT atomic: the sweep SCANS the row (no armed sentinel, no
 * fresh presence), CONSULTS the live set (outside any transaction), and
 * then WRITES under the row lock. A heartbeat can land at any point of
 * that sequence. SprintBoard.tla does not see this race: its reaper reads
 * the oracle `sessGone` atomically, and its Heartbeat requires ~sessGone,
 * so a heartbeating session is never a reap candidate there. This module
 * models the non-atomic reap.
 *
 * THE FIX (both legs modeled):
 *   - the SCAN skips a claim whose last heartbeat is inside the window
 *     (ScanHonorsHeartbeat);
 *   - the WRITE re-checks under the row lock that the row is the snapshot
 *     the scan acted on (same token, same lease) and that no heartbeat
 *     landed inside the window since (RecheckUnderLock).
 *
 * WHAT IS CHECKED:
 *   NoReapOfFreshHeartbeat   (invariant) no reap ever lands on a claim
 *                            whose heartbeat is inside the window.
 *
 * SCOPE: the reaped worker's typed claim_reaped answer (claim_reaped.go) is
 * a response-shape property with no interleaving to explore; it is pinned
 * by the PG test TestPin_ClaimReaped_TypedAnswer, not modeled here.
 *
 * MODELING CHOICES: one row, one worker at a time (a reap re-feeds the row
 * and the next Claim mints a new token). Time is discrete; the window is
 * Window ticks. RC1's lapse arm and the dispatch drive are outside this
 * module (SprintBoard owns them); a lapsed lease simply makes the claim
 * no longer a reap candidate.
 ***************************************************************************)

EXTENDS Naturals

CONSTANTS MaxTime, MaxTokens, LeaseTime, Window,
          ScanHonorsHeartbeat, \* the scan predicate on last_heartbeat_at
          RecheckUnderLock     \* the guarded write's snapshot + heartbeat re-check
                               \* (FALSE = the pre-fix write: NEG_ReapAfterHeartbeat)

NoHb == 99   \* the SQL NULL of last_heartbeat_at (disjoint from 0..MaxTime)

VARIABLES now,
          token,     \* the row's claim token (0 = none)
          lease,     \* the lease expiry (meaningless when token = 0)
          hbAt,      \* last_heartbeat_at (NoHb = NULL)
          nextTok,   \* the next token to mint
          phase,     \* the reaper: "idle" | "scanned" (between scan and write)
          snapTok, snapLease, \* the snapshot the scan acted on
          badReap    \* history: a reap landed on a fresh heartbeat

vars == << now, token, lease, hbAt, nextTok, phase, snapTok, snapLease, badReap >>

Fresh == hbAt # NoHb /\ now < hbAt + Window
LiveLease == token # 0 /\ lease >= now

TypeOK == /\ now \in 0..MaxTime
          /\ token \in 0..MaxTokens
          /\ lease \in 0..(MaxTime + LeaseTime)
          /\ hbAt \in (0..MaxTime) \cup {NoHb}
          /\ nextTok \in 1..(MaxTokens + 1)
          /\ phase \in {"idle", "scanned"}
          /\ snapTok \in 0..MaxTokens
          /\ snapLease \in 0..(MaxTime + LeaseTime)
          /\ badReap \in BOOLEAN

Init == /\ now = 0
        /\ token = 0
        /\ lease = 0
        /\ hbAt = NoHb
        /\ nextTok = 1
        /\ phase = "idle"
        /\ snapTok = 0
        /\ snapLease = 0
        /\ badReap = FALSE

\* The dispatch mints a claim on the (re-fed) row.
Claim == /\ token = 0
         /\ nextTok <= MaxTokens
         /\ token' = nextTok
         /\ lease' = now + LeaseTime
         /\ hbAt' = NoHb
         /\ nextTok' = nextTok + 1
         /\ UNCHANGED << now, phase, snapTok, snapLease, badReap >>

\* The nudge response: the live worker answers with board_heartbeat — the
\* lease extends, last_heartbeat_at stamps (stage.go Heartbeat).
Heartbeat == /\ LiveLease
             /\ lease' = now + LeaseTime
             /\ hbAt' = now
             /\ UNCHANGED << now, token, nextTok, phase, snapTok, snapLease, badReap >>

Tick == /\ now < MaxTime
        /\ now' = now + 1
        /\ UNCHANGED << token, lease, hbAt, nextTok, phase, snapTok, snapLease, badReap >>

\* The sweep's scan: a live claim with no live-process evidence (the
\* presence/live-set legs are abstracted as absent — the incident's shape).
ReapScan == /\ phase = "idle"
            /\ LiveLease
            /\ ScanHonorsHeartbeat => ~Fresh
            /\ phase' = "scanned"
            /\ snapTok' = token
            /\ snapLease' = lease
            /\ UNCHANGED << now, token, lease, hbAt, nextTok, badReap >>

\* The guarded write under the row lock (one atomic step: the UPDATE's
\* WHERE re-evaluated against the row's latest version).
WriteGuard == /\ token = snapTok
              /\ LiveLease
              /\ RecheckUnderLock => (lease = snapLease /\ ~Fresh)

ReapWrite == /\ phase = "scanned"
             /\ phase' = "idle"
             /\ IF WriteGuard
                THEN /\ token' = 0
                     /\ lease' = 0
                     /\ hbAt' = NoHb
                     /\ badReap' = (badReap \/ Fresh)
                ELSE UNCHANGED << token, lease, hbAt, badReap >>
             /\ UNCHANGED << now, nextTok, snapTok, snapLease >>

\* End of the bounded run (explicit stutter, no deadlock at the clock bound).
Done == now = MaxTime /\ UNCHANGED vars

Next == Claim \/ Heartbeat \/ Tick \/ ReapScan \/ ReapWrite \/ Done

Spec == Init /\ [][Next]_vars

StateConstraint == now <= MaxTime /\ nextTok <= MaxTokens + 1

NoReapOfFreshHeartbeat == ~badReap


=============================================================================
