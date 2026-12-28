----------------------- MODULE BoardSweepConcurrency -----------------------
(***************************************************************************
 * The board reconciler's sweep vs ONE shared pgxpool: the resource model
 * the SprintBoard model abstracts away (there a sweep is one atomic Tick).
 * See README.md ("BoardSweepConcurrency.tla") for the Go code sites.
 *
 * The incident class (#2535, fixed by #2537, release 0.44.78): a goroutine
 * that HOLDS a board-pool connection (its own transaction's Begin()) asks
 * the SAME pool for a SECOND connection (a presence consult on the pool
 * instead of on the transaction). Hold-and-wait on one finite resource:
 *
 *   - the nudge lane: deliverLadderNudges fans out one goroutine per lapsed
 *     victim (NudgeDeliveryConcurrency, default 8); each stampLadderNudgeTx
 *     Begin()s, then nudgeOrdinalAnchorTx -> ladderV3Active -> ChannelState
 *     acquired from the pool. 8 goroutines x 1 held connection >= the
 *     pgxpool default MaxConns (max(4, NumCPU)) and every goroutine waits
 *     on a slot no goroutine frees; no deadline on the acquire. The sweep's
 *     wg.Wait() never returns and every other board route sharing the pool
 *     (the API's board handlers) hangs with it.
 *   - the busy belt (review round 0's 4th instance): rc1Reclaims' own sweep
 *     transaction called busyBeltRowVeto -> RowForAssignee on the pool. One
 *     sweep against a MaxConns=1 pool self-deadlocks with ZERO concurrency.
 *
 * The fix, modeled as constants so the lane can remove each defense:
 *
 *   NudgeThreaded / BeltThreaded - the consult rides the caller's own
 *       transaction (txQ{tx}: ChannelStateQ, ladderV3ActiveQ,
 *       RowForAssigneeQ ...): no second acquire. The root fix.
 *   AcquireTimeout - NudgeAcquireTimeout (default 15s) bounds every acquire
 *       the stamp path makes: exhaustion from ANY cause fails loudly (WARN,
 *       the row lapses to the next sweep) instead of hanging. It covers the
 *       delivery goroutines only - rc1Reclaims runs under the reconciler's
 *       root context, with no acquire deadline.
 *
 * Processes: 0 is the sweep goroutine (rc1Reclaims, then the post-commit
 * fan-out and its wg.Wait()); 1..Fanout are the nudge-delivery goroutines;
 * `api` is one board API route sharing the pool (an HTTP handler's read).
 ***************************************************************************)

EXTENDS Naturals, FiniteSets

CONSTANTS MaxConns,        \* the board pool's MaxConns
          Fanout,          \* concurrent nudge deliveries in one sweep
          NudgeThreaded,   \* stamp tx's presence consult rides the tx (#2537)
          BeltThreaded,    \* sweep tx's busy-belt veto rides the tx (#2537 r0)
          AcquireTimeout   \* NudgeAcquireTimeout bounds the stamp path's acquires

ASSUME MaxConns \in Nat \ {0} /\ Fanout \in Nat
ASSUME NudgeThreaded \in BOOLEAN /\ BeltThreaded \in BOOLEAN /\ AcquireTimeout \in BOOLEAN

VARIABLES pool,   \* idle connections in the pool
          pc,     \* per-goroutine program counter
          held,   \* per-goroutine connections held: subset of {"tx", "q"}
          api     \* the API request: "idle" | "want" (blocked in Acquire) | "has"
                  \* | "served"

vars == << pool, pc, held, api >>

Sweep == 0
Delivery == 1..Fanout
Proc == {Sweep} \cup Delivery

\* pc values. The sweep: begin -> inTx -> [wantQ ->] query -> wait -> done.
\* A delivery: unborn -> begin -> inTx -> [wantQ ->] query -> done, or
\* -> lapsed (its acquire timed out: the row lapses to the next sweep).
PC == {"unborn", "begin", "inTx", "wantQ", "query", "wait", "done", "lapsed"}

Threaded(p) == IF p = Sweep THEN BeltThreaded ELSE NudgeThreaded

\* Connections checked out of the pool.
InUse == (IF api = "has" THEN 1 ELSE 0) +
         Cardinality({p \in Proc : "tx" \in held[p]}) +
         Cardinality({p \in Proc : "q" \in held[p]})

\* THE DEADLINE PREMISE: the acquire deadline (15s) outlasts every HEALTHY
\* hold, so a timeout fires only on a pool that cannot drain - empty, and
\* every connection held by a goroutine that is itself blocked on the pool
\* (hold-and-wait). A finite-trace refinement the model collapses: a slow
\* but progressing holder releases before the deadline.
Stalled == /\ pool = 0
           /\ api # "has"
           /\ \A p \in Proc : held[p] # {} => pc[p] = "wantQ"

-----------------------------------------------------------------------------

Init == /\ pool = MaxConns
        /\ pc   = [p \in Proc |-> IF p = Sweep THEN "begin" ELSE "unborn"]
        /\ held = [p \in Proc |-> {}]
        /\ api  = "idle"

\* tx, err := s.store.pool.Begin(ctx) - one connection, held to Commit.
Begin(p) == /\ pc[p] = "begin"
            /\ pool > 0
            /\ pool' = pool - 1
            /\ held' = [held EXCEPT ![p] = {"tx"}]
            /\ pc'   = [pc EXCEPT ![p] = "inTx"]
            /\ UNCHANGED api

\* The presence consult made from inside the held transaction: threaded,
\* it is a query on the transaction's own connection (txQ{tx}); unthreaded,
\* it is a SECOND acquire from the same pool (the #2535 shape).
Consult(p) == /\ pc[p] = "inTx"
              /\ pc' = [pc EXCEPT ![p] = IF Threaded(p) THEN "query" ELSE "wantQ"]
              /\ UNCHANGED << pool, held, api >>

AcquireQ(p) == /\ pc[p] = "wantQ"
               /\ pool > 0
               /\ pool' = pool - 1
               /\ held' = [held EXCEPT ![p] = @ \cup {"q"}]
               /\ pc'   = [pc EXCEPT ![p] = "query"]
               /\ UNCHANGED api

\* tx.Commit + release of every connection the goroutine holds. The sweep's
\* commit is followed by the post-commit nudge pass (#2129): it fans out
\* the deliveries and parks in wg.Wait().
Commit(p) == /\ pc[p] = "query"
             /\ pool' = pool + Cardinality(held[p])
             /\ held' = [held EXCEPT ![p] = {}]
             /\ pc'   = IF p = Sweep
                        THEN [q \in Proc |-> IF q = Sweep THEN "wait"
                                             ELSE IF pc[q] = "unborn" THEN "begin" ELSE pc[q]]
                        ELSE [pc EXCEPT ![p] = "done"]
             /\ UNCHANGED api

\* wg.Wait() returns once every delivery goroutine has returned (stamped
\* or lapsed).
SweepReturns == /\ pc[Sweep] = "wait"
                /\ \A d \in Delivery : pc[d] \in {"done", "lapsed"}
                /\ pc' = [pc EXCEPT ![Sweep] = "done"]
                /\ UNCHANGED << pool, held, api >>

\* stampLadderNudgeTx's context.WithTimeout(NudgeAcquireTimeout): a blocked
\* acquire (Begin or the in-tx consult) fails, the deferred Rollback
\* releases what the goroutine holds, the row lapses to the next sweep.
\* Delivery goroutines only - the sweep's own tx runs under the root ctx.
Timeout(d) == /\ AcquireTimeout
              /\ pc[d] \in {"begin", "wantQ"}
              /\ Stalled
              /\ pool' = pool + Cardinality(held[d])
              /\ held' = [held EXCEPT ![d] = {}]
              /\ pc'   = [pc EXCEPT ![d] = "lapsed"]
              /\ UNCHANGED api

\* The environment: ONE board API request (an HTTP handler's board read),
\* arriving at any point of the sweep, acquires one connection from the
\* same pool and releases it. One request, not a loop: every step then
\* advances a finite program counter, so the state graph is acyclic apart
\* from the terminal stutter and weak fairness is exact - a looping route
\* would let the API recycle the one free connection forever while a
\* blocked acquire flickers enabled, a lasso pgxpool's FIFO acquire queue
\* (puddle's x/sync/semaphore.Weighted) excludes, and which only strong
\* fairness on every acquire could rule out (measured: TLC's liveness
\* tableau for 19 SF conjuncts did not fit a 4g heap).
ApiRequest == /\ api = "idle"
              /\ api' = "want"
              /\ UNCHANGED << pool, pc, held >>
ApiAcquire == /\ api = "want"
              /\ pool > 0
              /\ pool' = pool - 1
              /\ api' = "has"
              /\ UNCHANGED << pc, held >>
ApiRelease == /\ api = "has"
              /\ pool' = pool + 1
              /\ api' = "served"
              /\ UNCHANGED << pc, held >>

\* The run is over: the sweep returned and the request (if any) was served.
\* An explicit terminal stutter, so a finished run is not a TLC deadlock and
\* MC_*'s deadlock check flags only a wedged pool.
Finished == /\ pc[Sweep] = "done"
            /\ api \in {"idle", "served"}
            /\ UNCHANGED vars

Next == \/ Finished
        \/ \E p \in Proc : Begin(p) \/ Consult(p) \/ AcquireQ(p) \/ Commit(p)
        \/ SweepReturns
        \/ \E d \in Delivery : Timeout(d)
        \/ ApiRequest \/ ApiAcquire \/ ApiRelease

\* Every step is weakly fair: a continuously enabled step is eventually
\* taken (the Go scheduler, pgxpool's wakeups). ApiRequest is the
\* environment: it need not happen.
Fairness == /\ \A p \in Proc : /\ WF_vars(Begin(p)) /\ WF_vars(Consult(p))
                               /\ WF_vars(AcquireQ(p)) /\ WF_vars(Commit(p))
            /\ \A d \in Delivery : WF_vars(Timeout(d))
            /\ WF_vars(SweepReturns)
            /\ WF_vars(ApiAcquire) /\ WF_vars(ApiRelease)

Spec == Init /\ [][Next]_vars /\ Fairness

\* The state space is finite (one sweep, one request);
\* the constraint is a lane formality (every cfg must bound its space) and
\* must prune nothing.
StateConstraint == pool \leq MaxConns

-----------------------------------------------------------------------------

TypeOK == /\ pool \in 0..MaxConns
          /\ pc \in [Proc -> PC]
          /\ held \in [Proc -> SUBSET {"tx", "q"}]
          /\ api \in {"idle", "want", "has", "served"}

\* Every connection is either idle in the pool or held by exactly one owner.
PoolConservation == pool + InUse = MaxConns

\* THE CLASS (#2535; the Go static check pkg/lint/txacquire): no goroutine
\* waits on the pool while it holds a transaction from that pool.
NoHoldAndWait == \A p \in Proc : ~(pc[p] = "wantQ" /\ "tx" \in held[p])

\* Liveness. The sweep's wg.Wait() returns (no goroutine hangs forever).
SweepTerminates == <>(pc[Sweep] = "done")

\* Every sweep COMPLETES its work: it returns AND every delivery stamped
\* its row (none lapsed on a timed-out acquire). The timeout turns the
\* deadlock into lost work, it does not remove it.
EverySweepCompletes == <>(pc[Sweep] = "done" /\ \A d \in Delivery : pc[d] = "done")

\* A board API request that asks for a connection eventually gets one (the
\* #2535 outage: every board route sharing the pool hung).
ApiRouteServed == (api = "want") ~> (api = "has")

=============================================================================
