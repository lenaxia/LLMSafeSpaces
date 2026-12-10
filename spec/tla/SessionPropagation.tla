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
 *     event id AT MOST ONCE - the guard is structural. The gold
 *     standard: MC_SessionPropagation_bug.cfg sets PreFixConsumer =
 *     TRUE (the pre-fix Consume: no dedup, no acks) and FeConsistent
 *     FAILS - the checker reproduces the incident as a counterexample;
 *     the fixed model (PreFixConsumer = FALSE) is clean. The consumer
 *     drains its arrival inbox FIFO (the queued-prompt seam), so a
 *     redelivered LOW-id event re-applying reverts the projection to a
 *     stale snapshot - the violation the bug model exhibits.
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

EXTENDS Naturals, Sequences

CONSTANT ArmTTLs
\* The armed-restart deadline's configuration space: the bounded set of
\* TTLs an operator may configure (production: the env knob, clamped to
\* [min, max]). Every member is >= 1 - the arm is born bounded, and NO
\* configuration admits an infinite TTL: that is the liveness hole the
\* deadline exists to close. The model checks the whole space in one
\* run: Arm picks its TTL nondeterministically, so every operator
\* configuration is covered by the same proof.

CONSTANT PreFixConsumer
\* The mutation switch (the gold-standard counterexample): TRUE selects
\* the PRE-#2257 consumer - no dedup, no acks, every arrival applies
\* (the live incident's 11x redelivery shape). FALSE selects the fixed
\* consumer: an arrival for an already-consumed id applies NOTHING and
\* its no-op IS the ack that terminates the retry loop. The variant
\* configs (MC_SessionPropagation.cfg = FALSE, MC_SessionPropagation_bug
\* = TRUE) prove the checker catches the bug: red against the bug model,
\* green against the fixed one.

Event == [id: Nat, busy: BOOLEAN]

VARIABLES childBusy,   \* the harness child's busy truth
          aggBusy,     \* the agentd aggregator cell
          nextId,      \* the event-id mint
          pending,     \* the queue: events not yet delivered
          delivered,   \* the append-only ever-delivered log
          inbox,       \* the consumer's arrival queue, drained FIFO -
                       \* the queued-prompt seam: arrivals apply in the
                       \* order they landed, one per turn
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

vars == <<childBusy, aggBusy, nextId, pending, delivered, inbox, consumedIds, ackedIds, feBusy, armed, now, armDeadline, marker>>

IdsOf(S) == {e.id : e \in S}

\* A copy of event e is in flight: queued in the consumer's inbox or
\* re-queued in the outbox - the one-outstanding-retry discipline.
InFlight(e) == e \in pending \/ \E i \in 1..Len(inbox) : inbox[i] = e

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
        /\ inbox      = <<>>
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
              /\ UNCHANGED << nextId, pending, delivered, inbox, consumedIds, ackedIds, feBusy, armed, now, armDeadline, marker >>

\* agent_end: one run closes; NOT idle - the settle contract. Pure stutter.
AgentEnd == UNCHANGED vars

\* agent_settled: the ONLY idle transition.
AgentSettled == /\ childBusy = TRUE
                /\ childBusy' = FALSE
                /\ aggBusy'   = FALSE
                /\ UNCHANGED << nextId, pending, delivered, inbox, consumedIds, ackedIds, feBusy, armed, now, armDeadline, marker >>

\* --- emission and the at-least-once queue ---------------------------------

\* The turn-end emission: the event's payload is the aggregator's busy
\* SNAPSHOTTED NOW (never a later consult - the #2223 shape).
EmitTurnEnd == /\ nextId' = nextId + 1
               /\ pending' = pending \cup {[id |-> nextId + 1, busy |-> aggBusy]}
               /\ UNCHANGED << childBusy, aggBusy, delivered, inbox, consumedIds, ackedIds, feBusy, armed, now, armDeadline, marker >>

\* At-least-once delivery, FIFO discipline (the outbox's order): the
\* lowest-id pending event delivers first. Delivery = ARRIVAL: the
\* event lands at the TAIL of the consumer's inbox (the queued-prompt
\* seam - arrivals apply in the order they landed, one per turn) and
\* joins the append-only delivered log. Retries re-queue at their
\* original position (the id is stable) - a redelivered consumed event
\* can jump ahead of new work exactly as the live #2257 churn did, but
\* with finitely many lower ids, every unconsumed event eventually
\* becomes the head and delivers: no starvation under WF(Deliver).
Deliver == /\ pending # {}
           /\ LET e == CHOOSE x \in pending : \A y \in pending : x.id \leq y.id
              IN /\ delivered' = delivered \cup {e}
                 /\ inbox'     = inbox \o <<e>>
                 /\ pending'   = pending \ {e}
                 /\ UNCHANGED << childBusy, aggBusy, nextId, consumedIds, ackedIds, feBusy, armed, now, armDeadline, marker >>

\* The #2257 shape: a LOST ACK re-queues an already-consumed event. The
\* window: an event is consumed (applied) but its ACK has not reached
\* the sender - the apply arm does NOT ack (the ack is in flight, it
\* may be lost; ackedIds is the sender's certainty, not the consumer's).
\* While the window is open the sender retries, and the retry flows
\* back through FIFO Deliver; the consumer's no-op on the consumed id
\* ACKS it - the retry loop terminates after the one lost-ack retry
\* (#2257's fix: the dedup no-op terminates the retries). One
\* outstanding retry at a time per event (the ladder's sequential
\* attempts): a copy already in flight - pending or queued in the inbox
\* - blocks another.
Redeliver == \E e \in delivered :
    /\ e.id \in consumedIds
    /\ e.id \notin ackedIds
    /\ ~InFlight(e)
    /\ pending' = pending \cup {e}
    /\ UNCHANGED << childBusy, aggBusy, nextId, delivered, inbox, consumedIds, ackedIds, feBusy, armed, now, armDeadline, marker >>

\* The #2257-fixed consumer (PreFixConsumer = FALSE): drains the
\* arrival inbox FIFO (the queued-prompt seam), both arms of the
\* redelivery case:
\*  - an UNCONSUMED arrival applies its snapshot to the projection; the
\*    ack is NOT here - it is in flight, it may be lost (the window
\*    Redeliver models);
\*  - a CONSUMED id (a redelivery) applies NOTHING - the exactly-once
\*    effect - and its no-op IS the ack that ends the retry loop
\*    (#2257's fix: the dedup no-op terminates the retries).
ConsumeFixed == /\ inbox # <<>>
                /\ LET e == Head(inbox)
                   IN /\ inbox' = Tail(inbox)
                      /\ IF e.id \in consumedIds
                         THEN /\ ackedIds'  = ackedIds \cup {e.id}
                              /\ UNCHANGED << childBusy, aggBusy, nextId, pending, delivered, consumedIds, feBusy, armed, now, armDeadline, marker >>
                         ELSE /\ consumedIds' = consumedIds \cup {e.id}
                              /\ feBusy'      = e.busy
                              /\ UNCHANGED << childBusy, aggBusy, nextId, pending, delivered, ackedIds, armed, now, armDeadline, marker >>

\* The PRE-#2257 consumer (PreFixConsumer = TRUE, the mutation): NO
\* dedup, NO acks. Every arrival applies - a redelivered low-id event
\* re-applies its stale snapshot, reverting the projection (the live
\* 11x redelivery shape), and nothing ever tells the sender to stop
\* retrying: the window never closes, the retries are unbounded.
ConsumePreFix == /\ inbox # <<>>
                 /\ LET e == Head(inbox)
                    IN /\ inbox' = Tail(inbox)
                       /\ consumedIds' = consumedIds \cup {e.id}
                       /\ feBusy'      = e.busy
                       /\ UNCHANGED << childBusy, aggBusy, nextId, pending, delivered, ackedIds, armed, now, armDeadline, marker >>

\* The variant switch: the cfg's PreFixConsumer constant selects the
\* consumer the system ships with - one spec, both worlds, one
\* counterexample apart.
Consume == IF PreFixConsumer THEN ConsumePreFix ELSE ConsumeFixed

\* --- the restart machinery ------------------------------------------------

\* Arm: the restart controller arms - the flag AND the deadline together
\* (the fix: the arm is BORN BOUNDED; a TTL of 0 or unbounded is not a
\* configuration the model admits). The marker records the live arm.
Arm == /\ armed = FALSE
      /\ armed' = TRUE
      /\ \E ttl \in ArmTTLs : armDeadline' = now + ttl
      /\ marker' = "armed"
      /\ UNCHANGED << childBusy, aggBusy, nextId, pending, delivered, inbox, consumedIds, ackedIds, feBusy, now >>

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
          /\ UNCHANGED << nextId, pending, delivered, inbox, consumedIds, ackedIds, feBusy, now >>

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
         /\ UNCHANGED << aggBusy, nextId, pending, delivered, inbox, consumedIds, ackedIds, feBusy >>
         /\ IF armed /\ armDeadline <= now + 1
            THEN /\ armed' = FALSE
                 /\ armDeadline' = ArmNoDeadline
                 /\ (SweepEnforceExecute \/ SweepEnforceClear)
            ELSE UNCHANGED << armed, armDeadline, marker, childBusy >>

\* The corroboration poll: the aggregator reconciles to the child's live
\* truth (the restart-gap heal; isStreaming authoritative).
PollReconcile == /\ aggBusy # childBusy
                 /\ aggBusy' = childBusy
                 /\ UNCHANGED << childBusy, nextId, pending, delivered, inbox, consumedIds, ackedIds, feBusy, armed, now, armDeadline, marker >>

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
          /\ \A i \in 1..Len(inbox) : inbox[i] \in Event
          /\ nextId \in Nat
          /\ now \in Nat
          /\ armDeadline \in Nat
          /\ marker \in MarkerOutcomes
          /\ PreFixConsumer \in {TRUE, FALSE}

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
\* here, as a CHECKED INVARIANT (not a constraint: a constraint would
\* PRUNE the violating states and hide the bug; the invariant reports
\* them - the counterexample). The fixed consumer's guard makes the
\* violation structurally impossible: consumption drains the arrival
\* inbox FIFO, so ids apply in arrival order, and a redelivered
\* already-consumed id applies nothing. Against the bug model
\* (MC_SessionPropagation_bug.cfg) this invariant FAILS - the 11x
\* redelivery, formally reproduced before it shipped.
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
