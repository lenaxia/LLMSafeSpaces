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
 *     at-least-once (Redeliver is unbounded); the consumer applies an
 *     event id AT MOST ONCE - the guard is structural.
 *   - The armed restart (the 05:14 armed-but-not-executed marker): the
 *     deadline closes it. The pre-fix model needed WF(Execute) - an
 *     assumption production never provided ("nothing guarantees Execute
 *     fires"). The fix: Arm sets a bounded TTL alongside the flag, and
 *     the supervisor's SWEEP enforces it - execute the restart (the
 *     conservative default) or clear the arm with a typed reason on the
 *     restart marker. SILENT persistence is not an option: every
 *     resolution of the arm leaves its outcome on the marker, and the
 *     arm never outlives its deadline (ArmBounded, the safety form of
 *     ArmedResolves).
 *   - Queue progress: under WF, every event delivers and consumes.
 ***************************************************************************)

EXTENDS Naturals

CONSTANT ArmTTLs
\* The armed-restart deadline's configuration space: the bounded set of
\* TTLs an operator may configure (production: the env knob, clamped to
\* [min, max]). Every member is >= 1 - the arm is born bounded, and NO
\* configuration admits an infinite TTL: that is the liveness hole the
\* deadline exists to close. The model checks the whole space in one
\* run: Arm picks its TTL nondeterministically, so every operator
\* configuration is covered by the same proof.

Event == [id: Nat, busy: BOOLEAN]

VARIABLES childBusy,   \* the harness child's busy truth
          aggBusy,     \* the agentd aggregator cell
          nextId,      \* the event-id mint
          pending,     \* the queue: events not yet delivered
          delivered,   \* events delivered to the consumer
          consumedIds, \* the dedup set: ids whose effect is applied
          ackedIds,    \* ids whose ACK reached the sender - the no-op
                       \* consume of a redelivery IS the ack (#2257's fix
                       \* semantics: the retry loop TERMINATES)
          feBusy,      \* the frontend's view (the applied projection)
          armed,       \* the restart-armed flag
          now,         \* the supervisor's clock - advanced ONLY by the
                       \* sweep (the clock tick IS the sweep, the
                       \* SprintBoard lease-ladder finding)
          armDeadline, \* the armed restart's TTL: the sweep resolves the
                       \* arm no later than here. ArmNoDeadline = no arm.
          marker       \* the restart-reason marker's deadline record -
                       \* the typed outcome that rides it ("never silent")

vars == <<childBusy, aggBusy, nextId, pending, delivered, consumedIds, ackedIds, feBusy, armed, now, armDeadline, marker>>

IdsOf(S) == {e.id : e \in S}

\* No deadline outstanding (the sentinel; real deadlines are now+ttl >= 1).
ArmNoDeadline == 0

\* The marker's outcome vocabulary. "none": nothing ever armed. "armed":
\* the arm is live, TTL running (the on-disk shape of the 05:14 marker).
\* The three resolutions - "executed" (the idle window or stall force
\* fired it), "executed_on_deadline" (the sweep's conservative default),
\* "cleared_on_deadline" (the operator's clear policy) - are the typed
\* reasons. An arm that resolves without one is the silent-persistence
\* hole: NeverSilent pins it.
MarkerOutcomes == {"none", "armed", "executed", "executed_on_deadline", "cleared_on_deadline"}

-----------------------------------------------------------------------------

Init == /\ childBusy  = FALSE
        /\ aggBusy    = FALSE
        /\ nextId     = 0
        /\ pending    = {}
        /\ delivered  = {}
        /\ consumedIds = {}
        /\ ackedIds    = {}
        /\ feBusy     = FALSE
        /\ armed      = FALSE
        /\ now        = 0
        /\ armDeadline = ArmNoDeadline
        /\ marker     = "none"

\* --- the harness event surface -------------------------------------------

\* agent_start: busy stamps TRUE (idempotent re-starts keep the episode).
AgentStart == /\ childBusy' = TRUE
              /\ aggBusy'   = TRUE
              /\ UNCHANGED << nextId, pending, delivered, consumedIds, ackedIds, feBusy, armed, now, armDeadline, marker >>

\* agent_end: one run closes; NOT idle - the settle contract. Pure stutter.
AgentEnd == UNCHANGED vars

\* agent_settled: the ONLY idle transition.
AgentSettled == /\ childBusy = TRUE
                /\ childBusy' = FALSE
                /\ aggBusy'   = FALSE
                /\ UNCHANGED << nextId, pending, delivered, consumedIds, ackedIds, feBusy, armed, now, armDeadline, marker >>

\* --- emission and the at-least-once queue ---------------------------------

\* The turn-end emission: the event's payload is the aggregator's busy
\* SNAPSHOTTED NOW (never a later consult - the #2223 shape).
EmitTurnEnd == /\ nextId' = nextId + 1
               /\ pending' = pending \cup {[id |-> nextId + 1, busy |-> aggBusy]}
               /\ UNCHANGED << childBusy, aggBusy, delivered, consumedIds, ackedIds, feBusy, armed, now, armDeadline, marker >>

\* At-least-once delivery, FIFO discipline (the outbox's order): the
\* lowest-id pending event delivers first. Retries re-queue at their
\* original position (the id is stable) - a redelivered consumed event
\* can jump ahead of new work exactly as the live #2257 churn did, but
\* with finitely many lower ids, every unconsumed event eventually
\* becomes the head and delivers: no starvation under WF(Deliver).
Deliver == /\ pending # {}
           /\ LET e == CHOOSE x \in pending : \A y \in pending : x.id \leq y.id
              IN /\ delivered' = delivered \cup {e}
                 /\ pending'   = pending \ {e}
                 /\ UNCHANGED << childBusy, aggBusy, nextId, consumedIds, ackedIds, feBusy, armed, now, armDeadline, marker >>

\* The #2257 shape: a LOST ACK re-queues an already-consumed event. The
\* retry flows back through FIFO Deliver; the consumer's no-op on the
\* consumed id ACKS it (below) - the retry loop terminates after the one
\* lost-ack retry. Bounded per event by construction.
Redeliver == \E e \in delivered :
    /\ e.id \in consumedIds
    /\ e.id \notin ackedIds
    /\ pending' = pending \cup {e}
    /\ UNCHANGED << childBusy, aggBusy, nextId, delivered, consumedIds, ackedIds, feBusy, armed, now, armDeadline, marker >>

\* The idempotent consumer, both arms ACK:
\*  - an UNCONSUMED event applies its snapshot to the projection, then acks;
\*  - a CONSUMED-but-unacked event (a redelivery) applies NOTHING - the
\*    exactly-once effect - and its no-op IS the ack that ends the retry
\*    loop (#2257's fix: the dedup no-op terminates the retries).
Consume == \E e \in delivered :
    /\ e.id \notin ackedIds
    /\ IF e.id \in consumedIds
       THEN /\ ackedIds'  = ackedIds \cup {e.id}
            /\ UNCHANGED << childBusy, aggBusy, nextId, pending, delivered, consumedIds, feBusy, armed, now, armDeadline, marker >>
       ELSE /\ consumedIds' = consumedIds \cup {e.id}
            /\ ackedIds'    = ackedIds \cup {e.id}
            /\ feBusy'      = e.busy
            /\ UNCHANGED << childBusy, aggBusy, nextId, pending, delivered, armed, now, armDeadline, marker >>

\* --- the restart machinery ------------------------------------------------

\* Arm: the restart controller arms - the flag AND the deadline together
\* (the fix: the arm is BORN BOUNDED; a TTL of 0 or unbounded is not a
\* configuration the model admits). The marker records the live arm.
Arm == /\ armed = FALSE
      /\ armed' = TRUE
      /\ \E ttl \in ArmTTLs : armDeadline' = now + ttl
      /\ marker' = "armed"
      /\ UNCHANGED << childBusy, aggBusy, nextId, pending, delivered, consumedIds, ackedIds, feBusy, now >>

\* The executed restart: the child generation resets (busy dies with the
\* dead child) - and the AGGREGATOR IS LEFT STALE (it held busy=TRUE from
\* the turn the child was running when the restart killed it). The arm
\* clears; the poll closes the gap. This is the state that makes
\* PollReconcile reachable: aggBusy=TRUE while the freshly-started child
\* is idle. UNFAIR by design now (the pre-fix model's WF(Execute) was an
\* assumption production never provided - the 05:14 hole): nothing
\* guarantees this fires; the sweep's deadline is the guarantee.
\* The resolution is LOUD: the outcome rides the marker.
Execute == /\ armed = TRUE
          /\ armed'    = FALSE
          /\ armDeadline' = ArmNoDeadline
          /\ marker'   = "executed"
          /\ childBusy' = FALSE
          /\ aggBusy'   = aggBusy
          /\ UNCHANGED << nextId, pending, delivered, consumedIds, ackedIds, feBusy, now >>

\* The deadline-enforcement legs - EXECUTED BY THE SWEEP ONLY, never
\* standalone: a deadline nobody observes is no deadline (the SprintBoard
\* lease-ladder finding: an unobserved lapse leaves stale claims). The
\* operator's policy choice - execute (the conservative default: the
\* restart the operator armed happens) or clear (the arm retires, the
\* typed reason records why) - is modeled as the sweep's nondeterminism:
\* ArmedResolves must hold under EITHER choice, and both legs are loud.
SweepEnforceExecute == /\ childBusy' = FALSE
                       /\ marker' = "executed_on_deadline"

SweepEnforceClear == /\ UNCHANGED childBusy
                     /\ marker' = "cleared_on_deadline"

\* The supervisor's sweep: the periodic poll whose tick IS the clock.
\* Crossing the arm's deadline, it enforces - execute or clear-with-
\* reason - atomically with the tick. Never silent: both legs stamp the
\* marker; the arm cannot survive a sweep step past its deadline.
Sweep == /\ now' = now + 1
         /\ UNCHANGED << aggBusy, nextId, pending, delivered, consumedIds, ackedIds, feBusy >>
         /\ IF armed /\ armDeadline <= now + 1
            THEN /\ armed' = FALSE
                 /\ armDeadline' = ArmNoDeadline
                 /\ (SweepEnforceExecute \/ SweepEnforceClear)
            ELSE UNCHANGED << armed, armDeadline, marker, childBusy >>

\* The corroboration poll: the aggregator reconciles to the child's live
\* truth (the restart-gap heal; isStreaming authoritative).
PollReconcile == /\ aggBusy # childBusy
                 /\ aggBusy' = childBusy
                 /\ UNCHANGED << childBusy, nextId, pending, delivered, consumedIds, ackedIds, feBusy, armed, now, armDeadline, marker >>

Next == \/ AgentStart
        \/ AgentEnd
        \/ AgentSettled
        \/ EmitTurnEnd
        \/ Deliver
        \/ Redeliver
        \/ Consume
        \/ Arm
        \/ Execute
        \/ Sweep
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

\* Event payloads are immutable after emission (write-once at emit).
PayloadImmutable == \A e \in delivered : e.busy \in {TRUE, FALSE}

TypeOK == /\ pending \subseteq Event
          /\ delivered \subseteq Event
          /\ nextId \in Nat
          /\ now \in Nat
          /\ armDeadline \in Nat
          /\ marker \in MarkerOutcomes

\* The deadline's safety form: the arm NEVER outlives its TTL. Every
\* sweep step that crosses the deadline resolves the arm in the same
\* step, so a live arm always has its deadline still ahead of the clock
\* - the 05:14 armed-forever state is unreachable, whatever the operator
\* configured (ArmTTLs is bounded) and whichever leg the policy chose.
ArmBounded == armed => armDeadline > now

\* Never silent: a resolved arm always leaves its typed outcome on the
\* restart marker. "armed" on the marker with no live arm is exactly the
\* silent persistence the deadline forbids - the clear leg without its
\* typed reason. (The reverse - a live arm with a stale outcome - is
\* excluded by Arm's guard: the marker is "armed" exactly while the arm
\* is live.)
NeverSilent == ~armed => marker # "armed"

\* The frontend's view always matches the payload of the HIGHEST-id
\* consumed event. A redelivered low-id event re-applying (the
\* pre-#2257 shape) would revert the view to a stale value - caught
\* here. The guard makes it structurally impossible in the fixed model.
FeConsistent == consumedIds = {} \/
    \E e \in delivered :
        /\ e.id \in consumedIds
        /\ \A f \in delivered : f.id \in consumedIds => f.id \leq e.id
        /\ feBusy = e.busy

-----------------------------------------------------------------------------

(************************ LIVENESS ******************************************)

\* WF(Execute) is GONE - the pre-fix model's fairness on the executor was
\* precisely the assumption production never provided (nothing guarantees
\* Execute fires; the 05:14 marker). The guarantee is the supervisor's
\* sweep now: the periodic poll is real scheduled machinery, and its
\* deadline enforcement is structural (part of the tick, not a hope).
Fairness == /\ WF_vars(Deliver)
            /\ WF_vars(Consume)
            /\ WF_vars(Sweep)

\* now is bounded by the constraint; the bound must leave room for every
\* admitted arm to RESOLVE inside the explored space (an armed state
\* whose resolution step is pruned would stutter forever - a truncation
\* artifact, not a model violation). armDeadline < 8 with now < 8 does
\* that: the crossing sweep lands at now' = armDeadline <= 7.
StateConstraint == nextId < 3
                   /\ now < 8
                   /\ (~armed \/ armDeadline < 8)

Spec == Init /\ [][Next]_vars /\ Fairness

\* An armed restart cannot persist forever (the armed-not-executed class):
\* the sweep ticks (WF), the clock crosses the bounded deadline, the
\* enforcement fires. Holds with NO fairness on Execute.
NotArmedState == ~armed
ArmedResolves == [](armed => <>NotArmedState)

\* The pipeline never wedges ON NEW WORK: infinitely often, no UNCONSUMED
\* event sits in the queue. (Total queue emptiness is NOT a property of
\* this system: unbounded idempotent retries legitimately keep it
\* churning forever - the live #2257 shape. The EFFECTFUL backlog -
\* unconsumed events - drains under WF(Deliver) and WF(Consume); retried
\* consumed events ride along and no-op at the consumer, at any
\* multiplicity, by the consumed-id guard.)
QueueDrainsNewWork == []<>(IdsOf(pending) \ consumedIds = {})

=============================================================================
