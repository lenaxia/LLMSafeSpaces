--------------------------- MODULE RequeueFairness ---------------------------
(***************************************************************************
 * The fail-verdict requeue's ordering, checked in BOTH directions
 * (tsk-torrid-pulley-types, owner decision 2026-12-30; pkg/board/requeue.go).
 *
 * A fail verdict re-queues its story to backlog. candidateSQL
 * (pkg/board/engine.go) orders the project's candidates
 *   (requeued_at IS NULL), COALESCE(requeued_at, created_at), id
 * - re-queued rows first, FIFO among them, then never-started rows in
 * creation order. That ordering key (not a priority field: #1747 / design
 * 0082 Q7) raises two starvation questions:
 *
 *   1. RequeuedEventuallyRepicked - a re-queued story is eventually picked
 *      again (it is not parked behind never-started work forever).
 *      Born-red: NEG_RequeueNeverRepicked here and in SprintBoard.tla.
 *   2. NeverStartedEventuallyPicked - a never-started story is eventually
 *      picked even though re-queued stories always sort ahead of it. This
 *      holds ONLY because of the per-story review-round cap: a story that
 *      keeps failing review lands failed at ReviewRoundCap instead of
 *      re-queuing forever at the head of the queue. Born-red:
 *      NEG_RequeueUncapped (the cap removed: a story that always fails
 *      review loops ahead of the never-started story forever).
 *
 * SprintBoard.tla carries the requeue transition inside the full engine,
 * but its token bound (nextToken < 7) cuts every requeue loop short, so the
 * second direction - an INFINITE requeue loop - is unexpressible there.
 * This model abstracts everything but the loop: one project, WorkerSlots
 * seats, stories cycling backlog -> working -> review -> (done | backlog |
 * failed). There is no clock and no token counter, so the requeue loop is
 * a real cycle in the state graph and the starvation lasso is findable.
 *
 * The queue of re-queued stories is a sequence (FIFO by requeued_at). With
 * the cap removed the per-story round counter is not advanced (it would
 * be unbounded); every other behaviour is identical.
 ***************************************************************************)

EXTENDS Naturals, Sequences, FiniteSets

CONSTANTS NStories,
          Slots,
          ReviewRoundCap,
          Capped,           \* the review-round cap is enforced (FALSE: NEG_RequeueUncapped)
          RequeueClaimable  \* the candidate set includes re-queued rows
                            \* (FALSE: NEG_RequeueNeverRepicked)

VARIABLES stage,   \* [Story -> {"backlog","working","review","done","failed"}]
          rounds,  \* [Story -> 0..ReviewRoundCap] tasks.review_rounds
          rq       \* Seq(Story): the re-queued backlog rows, FIFO by requeued_at

vars == << stage, rounds, rq >>

Story == 1..NStories

InQueue(s) == \E i \in 1..Len(rq) : rq[i] = s
Working == {s \in Story : stage[s] = "working"}
SeatFree == Cardinality(Working) < Slots

\* Never-started backlog (requeued_at IS NULL).
Fresh(s) == stage[s] = "backlog" /\ ~InQueue(s)

Remove(q, s) == SelectSeq(q, LAMBDA x : x # s)

Init == /\ stage  = [s \in Story |-> "backlog"]
        /\ rounds = [s \in Story |-> 0]
        /\ rq     = << >>

\* The dispatch pick (candidateSQL's ORDER BY): the head of the requeue
\* queue when re-queued rows are candidates, else the lowest-id
\* never-started row. The claim passes the normal slot gate.
Claim ==
    /\ SeatFree
    /\ IF RequeueClaimable /\ rq # << >>
          THEN LET s == Head(rq)
               IN /\ stage' = [stage EXCEPT ![s] = "working"]
                  /\ rq' = Tail(rq)
          ELSE \E s \in Story :
                  /\ Fresh(s)
                  /\ \A t \in Story : Fresh(t) => s \leq t
                  /\ stage' = [stage EXCEPT ![s] = "working"]
                  /\ rq' = rq
    /\ UNCHANGED rounds

\* The worker moves its story to review (its seat frees).
ToReview(s) == /\ stage[s] = "working"
               /\ stage' = [stage EXCEPT ![s] = "review"]
               /\ UNCHANGED << rounds, rq >>

Approve(s) == /\ stage[s] = "review"
              /\ stage' = [stage EXCEPT ![s] = "done"]
              /\ UNCHANGED << rounds, rq >>

\* The fail verdict: re-queue to backlog (FIFO tail), or - at the cap -
\* fail for a human.
FailVerdict(s) ==
    /\ stage[s] = "review"
    /\ IF Capped /\ rounds[s] + 1 >= ReviewRoundCap
          THEN /\ stage'  = [stage EXCEPT ![s] = "failed"]
               /\ rounds' = [rounds EXCEPT ![s] = @ + 1]
               /\ rq' = rq
          ELSE /\ stage'  = [stage EXCEPT ![s] = "backlog"]
               /\ rounds' = IF Capped THEN [rounds EXCEPT ![s] = @ + 1] ELSE rounds
               /\ rq' = Append(Remove(rq, s), s)

\* The review always ends in SOME verdict - but which one is adversarial
\* (a reviewer may fail a story forever): fairness is on the verdict, not
\* on approval.
Verdict(s) == Approve(s) \/ FailVerdict(s)

\* Every story terminal: the board idles (stuttering, not a deadlock).
Terminated == /\ \A s \in Story : stage[s] \in {"done", "failed"}
              /\ UNCHANGED vars

Next == \/ Claim
        \/ \E s \in Story : ToReview(s) \/ Verdict(s)
        \/ Terminated

Fairness == /\ WF_vars(Claim)
            /\ \A s \in Story : WF_vars(ToReview(s))
            /\ \A s \in Story : WF_vars(Verdict(s))

Spec == Init /\ [][Next]_vars /\ Fairness

\* The state space is finite by construction (no clock, no counter beyond
\* the cap); the lane requires every MC config to declare a bound, and
\* this one prunes nothing (it restates TypeOK's queue length).
StateConstraint == Len(rq) \leq NStories

-----------------------------------------------------------------------------

TypeOK == /\ stage \in [Story -> {"backlog", "working", "review", "done", "failed"}]
          /\ rounds \in [Story -> 0..ReviewRoundCap]
          /\ \A i \in 1..Len(rq) : rq[i] \in Story
          /\ Len(rq) \leq NStories

\* The queue holds exactly the re-queued backlog rows, each once.
QueueWellFormed ==
    /\ \A i \in 1..Len(rq) : stage[rq[i]] = "backlog" /\ rounds[rq[i]] \geq (IF Capped THEN 1 ELSE 0)
    /\ \A i, j \in 1..Len(rq) : i # j => rq[i] # rq[j]

\* No overshoot: the requeue mints nothing; every claim passes the gate.
SeatsWithinSlots == Cardinality(Working) \leq Slots

\* The cap bounds every story's review rounds.
RoundsBounded == \A s \in Story : rounds[s] \leq ReviewRoundCap

\* The requeue priority (a step property): a never-started row is picked
\* only when no re-queued row is waiting; a re-queued row only as the
\* queue head.
RequeuePriority ==
    [][ \A s \in Story :
          (stage[s] = "backlog" /\ stage'[s] = "working") =>
            IF InQueue(s) THEN rq[1] = s
                          ELSE (RequeueClaimable => rq = << >>) ]_vars

\* Direction 1: a re-queued story is eventually picked again.
RequeuedEventuallyRepicked ==
    \A s \in Story : InQueue(s) ~> (stage[s] # "backlog")

\* Direction 2: a never-started story is eventually picked despite the
\* requeues sorting ahead of it.
NeverStartedEventuallyPicked ==
    \A s \in Story : Fresh(s) ~> (stage[s] # "backlog")

=============================================================================
