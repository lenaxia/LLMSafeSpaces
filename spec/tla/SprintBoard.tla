--------------------------- MODULE SprintBoard ---------------------------
(***************************************************************************
 * A TLA+ model of the LLMSafeSpaces Sprint Board orchestration engine.
 * See README.md for the mapping from actions/invariants to the production
 * machinery and the live-incident classes each invariant pins.
 ***************************************************************************)

EXTENDS Naturals

CONSTANTS NStories, NWorkers, NCrit, LeaseTime, MaxAttempts, Cooldown

VARIABLES stage, claim, attempts, cooldown, crit, evidence, now, nextToken

Story == 1..NStories
Worker == 1..NWorkers
Criterion == 1..NCrit
Stage == { "backlog", "in_progress", "in_review", "done", "failed" }

NoClaim == [holder |-> 1, token |-> 0, role |-> "implementer", expiry |-> 0]
IsNoClaim(c) == c.token = 0

\* Dependency chain: story s+1 is blocked by story s.
Blocked(s) == s > 1 /\ stage[s-1] # "done"

Ready(s) == /\ stage[s] = "backlog"
             /\ ~Blocked(s)
             /\ cooldown[s] \leq now
             /\ IsNoClaim(claim[s])

-----------------------------------------------------------------------------

Init == /\ stage      = [s \in Story |-> "backlog"]
        /\ claim      = [s \in Story |-> NoClaim]
        /\ attempts   = [s \in Story |-> 0]
        /\ cooldown   = [s \in Story |-> 0]
        /\ crit       = [s \in Story |-> [c \in Criterion |-> FALSE]]
        /\ evidence   = [s \in Story |-> FALSE]
        /\ now        = 0
        /\ nextToken  = 0

\* The engine claims the FIFO-first ready story and assigns a worker.
EngineClaim == \E w \in Worker :
    LET ready == {s \in Story : Ready(s)}
    IN /\ ready # {}
       /\ LET s == CHOOSE x \in ready : \A y \in ready : x \leq y
          IN /\ stage'    = [stage EXCEPT ![s] = "in_progress"]
             /\ claim'    = [claim EXCEPT ![s] = [holder |-> w,
                                                  token  |-> nextToken + 1,
                                                  role   |-> "implementer",
                                                  expiry |-> now + LeaseTime]]
             /\ attempts' = [attempts EXCEPT ![s] = @ + 1]
             /\ nextToken' = nextToken + 1
             /\ UNCHANGED << crit, evidence, cooldown, now >>

Heartbeat(s, w) == /\ ~IsNoClaim(claim[s])
                   /\ claim[s].holder = w
                   /\ claim[s].role = "implementer"
                   /\ claim' = [claim EXCEPT ![s] = [@ EXCEPT !.expiry = now + LeaseTime]]
                   /\ UNCHANGED << stage, attempts, cooldown, crit, evidence, now, nextToken >>

\* in_progress -> in_review: the worker's claim is consumed; the row re-arms
\* (NoClaim) for the reviewer's claim.
ToReview(s, w) == /\ stage[s] = "in_progress"
                  /\ ~IsNoClaim(claim[s])
                  /\ claim[s].holder = w
                  /\ claim[s].role = "implementer"
                  /\ stage' = [stage EXCEPT ![s] = "in_review"]
                  /\ claim' = [claim EXCEPT ![s] = NoClaim]
                  /\ UNCHANGED << attempts, cooldown, crit, evidence, now, nextToken >>

ReviewerClaim(s, w) == /\ stage[s] = "in_review"
                      /\ IsNoClaim(claim[s])
                      /\ claim' = [claim EXCEPT ![s] = [holder |-> w,
                                                        token  |-> nextToken + 1,
                                                        role   |-> "reviewer",
                                                        expiry |-> now + LeaseTime]]
                      /\ nextToken' = nextToken + 1
                      /\ UNCHANGED << stage, attempts, cooldown, crit, evidence, now >>

\* The reviewer (in_review claimant) checks off a criterion. Workers cannot
\* self-certify (the #1946 ruling): the guard requires the reviewer claim.
CheckCriterion(s, c, w) == /\ stage[s] = "in_review"
                           /\ ~IsNoClaim(claim[s])
                           /\ claim[s].holder = w
                           /\ claim[s].role = "reviewer"
                           /\ crit' = [crit EXCEPT ![s] = [@ EXCEPT ![c] = TRUE]]
                           /\ UNCHANGED << stage, claim, attempts, cooldown, evidence, now, nextToken >>

AttachEvidence(s, w) == /\ stage[s] = "in_review"
                        /\ ~IsNoClaim(claim[s])
                        /\ claim[s].holder = w
                        /\ claim[s].role = "reviewer"
                        /\ evidence' = [evidence EXCEPT ![s] = TRUE]
                        /\ UNCHANGED << stage, claim, attempts, cooldown, crit, now, nextToken >>

\* Approve: the Done guard - ALL criteria met AND evidence, else refusal.
Approve(s, w) == /\ stage[s] = "in_review"
                 /\ ~IsNoClaim(claim[s])
                 /\ claim[s].holder = w
                 /\ claim[s].role = "reviewer"
                 /\ \A c \in Criterion : crit[s][c]
                 /\ evidence[s]
                 /\ stage' = [stage EXCEPT ![s] = "done"]
                 /\ claim' = [claim EXCEPT ![s] = NoClaim]
                 /\ UNCHANGED << attempts, cooldown, crit, evidence, now, nextToken >>

\* Fail: findings embedded, bounce to a fresh implementer; at the cap the
\* failure terminus + cooldown take over (the escalation).
\* in_progress with NO claim (the bounce target) needs a re-claim path:
\* the engine re-claims bounced stories just like backlog ones. This is
\* the FAIL-bounce exit: the implementer failed, the story returns to
\* A bounced story is only re-claimable if its dependencies still hold.
BlockedReclaim(s) == ~Blocked(s)

\* in_progress with no claim, and the next EngineClaim picks it up.
Reclaim(s, w) == /\ stage[s] = "in_progress"
               /\ IsNoClaim(claim[s])
               /\ BlockedReclaim(s)
               /\ cooldown[s] \leq now
               /\ claim' = [claim EXCEPT ![s] = [holder |-> w,
                                                 token  |-> nextToken + 1,
                                                 role   |-> "implementer",
                                                 expiry |-> now + LeaseTime]]
               /\ nextToken' = nextToken + 1
               /\ UNCHANGED << stage, attempts, cooldown, crit, evidence, now >>

\* A bounced story is only re-claimable if its dependencies still hold.

Fail(s, w) == /\ stage[s] = "in_review"
              /\ ~IsNoClaim(claim[s])
              /\ claim[s].holder = w
              /\ claim[s].role = "reviewer"
              /\ IF attempts[s] \geq MaxAttempts
                 THEN /\ stage'    = [stage EXCEPT ![s] = "failed"]
                      /\ cooldown' = [cooldown EXCEPT ![s] = now + Cooldown]
                      /\ claim'    = [claim EXCEPT ![s] = NoClaim]
                      /\ UNCHANGED << attempts, crit, evidence, now, nextToken >>
                 ELSE /\ stage' = [stage EXCEPT ![s] = "in_progress"]
                      /\ claim' = [claim EXCEPT ![s] = NoClaim]
                      /\ UNCHANGED << attempts, cooldown, crit, evidence, now, nextToken >>

\* The rearm: failed -> backlog, attempts reset (the fresh-judgment ledger).
Rearm(s) == /\ stage[s] = "failed"
            /\ stage'    = [stage EXCEPT ![s] = "backlog"]
            /\ attempts' = [attempts EXCEPT ![s] = 0]
            /\ cooldown' = [cooldown EXCEPT ![s] = 0]
            /\ UNCHANGED << claim, crit, evidence, now, nextToken >>

\* Lease lapse: the claim drops at expiry; the row keeps its stage and
\* re-enters the pool (the wedge remedy's visibility).
LeaseLapse(s) == /\ ~IsNoClaim(claim[s])
                /\ claim[s].expiry < now
                /\ claim' = [claim EXCEPT ![s] = NoClaim]
                /\ UNCHANGED << stage, attempts, cooldown, crit, evidence, now, nextToken >>

\* The clock tick IS the lease-ladder sweep: every claim whose expiry has
\* passed is cleared atomically (the supervisor's periodic poll semantics -
\* a lapsed claim never survives past the sweep that observes it).
Tick == /\ now' = now + 1
        /\ claim' = [s \in Story |-> IF ~IsNoClaim(claim[s]) /\ claim[s].expiry < now + 1
                                    THEN NoClaim ELSE claim[s]]
        /\ UNCHANGED << stage, attempts, cooldown, crit, evidence, nextToken >>

Next == \/ EngineClaim
        \/ \E s \in Story, w \in Worker : \/ Heartbeat(s, w)
                                         \/ ToReview(s, w)
                                         \/ ReviewerClaim(s, w)
                                         \/ AttachEvidence(s, w)
                                         \/ Approve(s, w)
                                         \/ Fail(s, w)
                                         \/ Reclaim(s, w)
        \/ \E s \in Story, c \in Criterion, w \in Worker :
               CheckCriterion(s, c, w)
        \/ \E s \in Story : \/ LeaseLapse(s)
                           \/ Rearm(s)
        \/ Tick

-----------------------------------------------------------------------------

TypeOK == /\ stage \in [Story -> Stage]
          /\ attempts \in [Story -> 0..MaxAttempts]
          /\ now \in Nat
          /\ nextToken \in Nat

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

\* A blocked story is never claimed (the FIFO ready-set predicate).
BlockedStaysBacklog == \A s \in Story :
    Blocked(s) => IsNoClaim(claim[s]) /\ stage[s] = "backlog"

\* Live claims hold fresh-or-just-lapsed leases.
LeaseSanity == \A s \in Story :
    ~IsNoClaim(claim[s]) => claim[s].expiry \geq now - 1

StateConstraint == now < 4 /\ nextToken < 8

Spec == Init /\ [][Next]_<<stage, claim, attempts, cooldown, crit, evidence, now, nextToken>>

=============================================================================
