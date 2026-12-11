--------------------------- MODULE SessionPropagation ---------------------------
(***************************************************************************
 * A TLA+ model of session-state propagation in LLMSafeSpaces:
 * harness child -> agentd aggregator -> turn-end event -> at-least-once
 * delivery queue -> idempotent consumer -> API projection -> frontend.
 *
 * Pins the live-incident classes:
 *   - The settle contract (#1632): busy clears ONLY on agent_settled;
 *     agent_end is a diagnostic, never an idle transition. The busy
 *     inversion (#2223) cannot occur: emission snapshots the aggregator
 *     at emit time.
 *   - Exactly-once effect (#2257, the 11x redelivery): the queue is
 *     at-least-once (Redeliver is unbounded, LoseAck is the premise);
 *     the consumer applies an event id AT MOST ONCE - the guard is
 *     structural.
 *   - The replay order (#2275): the consumer applies the delivered
 *     stream in FIFO id order - a stale low-id event can never apply
 *     after a higher-id one (the projection is monotone in the id
 *     order; FeConsistent is CHECKED, not pruned).
 *   - The armed restart (the 05:14 armed-but-not-executed marker): WF
 *     over Execute makes a persistently-armed state a liveness violation.
 *   - Queue progress: under WF, every event delivers and consumes.
 ***************************************************************************)

EXTENDS Naturals

Event == [id: Nat, busy: BOOLEAN]

VARIABLES childBusy,   \* the harness child's busy truth
          aggBusy,     \* the agentd aggregator cell
          nextId,      \* the event-id mint
          pending,     \* the queue: events not yet delivered
          delivered,   \* events delivered to the consumer
          emitted,     \* HISTORY: every event record ever minted - the
                       \* write-once ledger PayloadImmutable checks the
                       \* queue against (the payload minted at emit is
                       \* the payload that rides, never a later consult)
          consumedIds, \* the dedup set: ids whose effect is applied
          ackedIds,    \* ids whose ACK reached the sender - the no-op
                       \* consume of a redelivery IS the ack (#2257's fix
                       \* semantics: the retry loop TERMINATES)
          lostIds,     \* ids whose ack was lost ONCE already - the bound
                       \* that makes the retry terminate: each event's
                       \* ack may be lost at most one time, after which
                       \* the no-op-as-ack sticks (the README's "one
                       \* lost-ack retry" semantics, now structural)
          feBusy,      \* the frontend's view (the applied projection)
          armed        \* the restart-armed flag

vars == <<childBusy, aggBusy, nextId, pending, delivered, emitted, consumedIds, ackedIds, lostIds, feBusy, armed>>

IdsOf(S) == {e.id : e \in S}

-----------------------------------------------------------------------------

Init == /\ childBusy  = FALSE
        /\ aggBusy    = FALSE
        /\ nextId     = 0
        /\ pending    = {}
        /\ delivered  = {}
        /\ emitted    = {}
        /\ consumedIds = {}
        /\ ackedIds    = {}
        /\ lostIds     = {}
        /\ feBusy     = FALSE
        /\ armed      = FALSE

\* --- the harness event surface -------------------------------------------

\* agent_start: busy stamps TRUE (idempotent re-starts keep the episode).
AgentStart == /\ childBusy' = TRUE
              /\ aggBusy'   = TRUE
              /\ UNCHANGED << nextId, pending, delivered, emitted, consumedIds, ackedIds, lostIds, feBusy, armed >>

\* agent_end: one run closes; NOT idle - the settle contract. Pure stutter.
AgentEnd == UNCHANGED vars

\* agent_settled: the ONLY idle transition.
AgentSettled == /\ childBusy = TRUE
                /\ childBusy' = FALSE
                /\ aggBusy'   = FALSE
                /\ UNCHANGED << nextId, pending, delivered, emitted, consumedIds, ackedIds, lostIds, feBusy, armed >>

\* --- emission and the at-least-once queue ---------------------------------

\* The turn-end emission: the event's payload is the aggregator's busy
\* SNAPSHOTTED NOW (never a later consult - the #2223 shape). The
\* minted record enters BOTH the queue and the emitted history in the
\* same step - byte-identical - so PayloadImmutable can check every
\* queued/delivered copy against the mint.
EmitTurnEnd == /\ nextId' = nextId + 1
               /\ pending' = pending \cup {[id |-> nextId + 1, busy |-> aggBusy]}
               /\ emitted'  = emitted  \cup {[id |-> nextId + 1, busy |-> aggBusy]}
               /\ UNCHANGED << childBusy, aggBusy, delivered, consumedIds, ackedIds, lostIds, feBusy, armed >>

\* At-least-once delivery, FIFO discipline (the outbox's order): the
\* lowest-id pending event delivers first. Retries re-queue at their
\* original position (the id is stable) - a redelivered consumed event
\* can jump ahead of new work exactly as the live #2257 churn did, but
\* the loss is bounded once per id (lostIds), so after the one retry the
\* ack sticks and every unconsumed event eventually becomes the head:
\* no starvation under WF(Deliver) - the retry-starvation lasso of the
\* UNBOUNDED-loss model is exactly what the bound eliminates.
Deliver == /\ pending # {}
           /\ LET e == CHOOSE x \in pending : \A y \in pending : x.id \leq y.id
              IN /\ delivered' = delivered \cup {e}
                 /\ pending'   = pending \ {e}
                 /\ UNCHANGED << childBusy, aggBusy, nextId, emitted, consumedIds, ackedIds, lostIds, feBusy, armed >>

\* The #2257 premise, bounded: an ACK can be LOST in transit - the id
\* leaves ackedIds while the effect stays applied - but at most ONCE per
\* id (lostIds). Unbounded loss reproduces the retry-starvation lasso
\* (a lost ack every round starves all later work under FIFO delivery,
\* even with the no-op-as-ack fix - WF(Deliver) is satisfied by the
\* retry's own deliveries); the one-loss bound is the environment
\* assumption under which the queue-drains liveness claim is made.
\* Without this transition at all, Redeliver and the no-op-as-ack arm
\* of Consume are dead code (the coverage 0:0 finding).
LoseAck == \E e \in delivered :
    /\ e.id \in ackedIds
    /\ e.id \notin lostIds
    /\ ackedIds' = ackedIds \ {e.id}
    /\ lostIds'  = lostIds \cup {e.id}
    /\ UNCHANGED << childBusy, aggBusy, nextId, pending, delivered, emitted, consumedIds, feBusy, armed >>

\* The #2257 shape: a LOST ACK re-queues an already-consumed event. The
\* retry flows back through FIFO Deliver; the consumer's no-op on the
\* consumed id ACKS it (below) - the retry loop terminates after the one
\* lost-ack retry (bounded per event by the lostIds bound above).
Redeliver == \E e \in delivered :
    /\ e.id \in consumedIds
    /\ e.id \notin ackedIds
    /\ pending' = pending \cup {e}
    /\ UNCHANGED << childBusy, aggBusy, nextId, delivered, emitted, consumedIds, ackedIds, lostIds, feBusy, armed >>

\* The idempotent consumer, both arms ACK, in the delivery's FIFO
\* order: the consumer applies the delivered stream in order (the
\* replay-ordering contract - #2275's TestSSEReplayOrdering class),
\* so the lowest-id unacked event is always next. A low-id event can
\* never apply after a higher-id one - the projection is monotone in
\* the id order, which is exactly what FeConsistent pins (checked as
\* an INVARIANT, not pruned as a constraint).
\*  - an UNCONSUMED event applies its snapshot to the projection, then acks;
\*  - a CONSUMED-but-unacked event (a redelivery after LoseAck) applies
\*    NOTHING - the exactly-once effect - and its no-op IS the ack that
\*    ends the retry loop (#2257's fix: the dedup no-op terminates the
\*    retries).
Consume == LET unacked == {f \in delivered : f.id \notin ackedIds}
           IN /\ unacked # {}
              /\ LET e == CHOOSE x \in unacked : \A y \in unacked : x.id \leq y.id
                 IN IF e.id \in consumedIds
                    THEN /\ ackedIds'  = ackedIds \cup {e.id}
                         /\ UNCHANGED << childBusy, aggBusy, nextId, pending, delivered, emitted, consumedIds, lostIds, feBusy, armed >>
                    ELSE /\ consumedIds' = consumedIds \cup {e.id}
                         /\ ackedIds'    = ackedIds \cup {e.id}
                         /\ feBusy'      = e.busy
                         /\ UNCHANGED << childBusy, aggBusy, nextId, pending, delivered, emitted, lostIds, armed >>

\* --- the restart machinery ------------------------------------------------

Arm == /\ armed = FALSE
      /\ armed' = TRUE
      /\ UNCHANGED << childBusy, aggBusy, nextId, pending, delivered, emitted, consumedIds, ackedIds, lostIds, feBusy >>

\* The executed restart: the child generation resets (busy dies with the
\* dead child) - and the AGGREGATOR IS LEFT STALE (it held busy=TRUE from
\* the turn the child was running when the restart killed it). The arm
\* clears; the poll closes the gap. This is the state that makes
\* PollReconcile reachable: aggBusy=TRUE while the freshly-started child
\* is idle.
Execute == /\ armed = TRUE
          /\ armed'    = FALSE
          /\ childBusy' = FALSE
          /\ aggBusy'   = aggBusy
          /\ UNCHANGED << nextId, pending, delivered, emitted, consumedIds, ackedIds, lostIds, feBusy >>

\* The corroboration poll: the aggregator reconciles to the child's live
\* truth (the restart-gap heal; isStreaming authoritative).
PollReconcile == /\ aggBusy # childBusy
                 /\ aggBusy' = childBusy
                 /\ UNCHANGED << childBusy, nextId, pending, delivered, emitted, consumedIds, ackedIds, lostIds, feBusy, armed >>

Next == \/ AgentStart
        \/ AgentEnd
        \/ AgentSettled
        \/ EmitTurnEnd
        \/ Deliver
        \/ Redeliver
        \/ LoseAck
        \/ Consume
        \/ Arm
        \/ Execute
        \/ PollReconcile

-----------------------------------------------------------------------------

(************************ SAFETY ********************************************)

\* The settle contract's observable: the aggregator never reports idle
\* while the child is busy (both clear together; the restart gap heals via
\* PollReconcile from the child's truth).
NoBusyInversion == aggBusy = FALSE => childBusy = FALSE

\* The queue is at-least-once: a retried (consumed) event legitimately
\* re-enters pending - pending and delivered may overlap after a retry
\* (delivered is the append-only ever-delivered log). The exactly-once
\* EFFECT is structural: Consume applies only ids not in consumedIds, so
\* a redelivered event has no enabled application, at any multiplicity.
QueueSanity == consumedIds \subseteq IdsOf(delivered)

\* Event payloads are immutable after emission: every record in the
\* queue or the delivery log is byte-identical to the record the mint
\* wrote at emit (the emitted history). A Deliver/Redeliver/Consume
\* rewrite that re-derives the payload from the CURRENT aggregator -
\* the #2223 later-consult shape - mints a record the history never
\* saw, and this FAILS (falsifiable: mutation MutD below).
PayloadImmutable == (pending \cup delivered) \subseteq emitted

TypeOK == /\ pending \subseteq Event
          /\ delivered \subseteq Event
          /\ emitted \subseteq Event
          /\ nextId \in Nat

\* The frontend's view always matches the payload of the HIGHEST-id
\* consumed event. A stale low-id event applying after a higher-id one
\* (the pre-#2257 revert, or an out-of-order consumer - the round-3
\* finding: e1 busy=FALSE and e2 busy=TRUE delivered FIFO, consumed in
\* reverse, feBusy reverting TRUE->FALSE) reverts the view to a stale
\* value - caught here. This is CHECKED AS AN INVARIANT (a CONSTRAINT
\* would silently prune violating states instead of failing - the
\* feconsistent-masked finding); the FIFO order of Consume is the guard
\* that makes it hold.
FeConsistent == consumedIds = {} \/
    \E e \in delivered :
        /\ e.id \in consumedIds
        /\ \A f \in delivered : f.id \in consumedIds => f.id \leq e.id
        /\ feBusy = e.busy

-----------------------------------------------------------------------------

(************************ LIVENESS ******************************************)

Fairness == /\ WF_vars(Deliver)
            /\ WF_vars(Consume)
            /\ WF_vars(Execute)

StateConstraint == nextId < 3

Spec == Init /\ [][Next]_vars /\ Fairness

\* An armed restart cannot persist forever (the armed-not-executed class).
NotArmedState == ~armed
ArmedResolves == [](armed => <>NotArmedState)

\* The pipeline never wedges ON NEW WORK: infinitely often, no UNCONSUMED
\* event sits in the queue. (Total queue emptiness is NOT a property of
\* this system: idempotent retries legitimately keep it churning - the
\* live #2257 shape - but the ack-loss bound (lostIds) makes each event's
\* retry terminate, so the churn is finite and the EFFECTFUL backlog -
\* unconsumed events - drains under WF(Deliver) and WF(Consume); retried
\* consumed events ride along and no-op at the consumer, at any
\* multiplicity, by the consumed-id guard.)
QueueDrainsNewWork == []<>(IdsOf(pending) \ consumedIds = {})

=============================================================================
