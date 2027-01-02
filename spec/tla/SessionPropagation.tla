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
 *
 * The #2319 protocol proof (tsk-dapper-carousel-drills) - the contract
 * "exactly-once per harness message id, generation-scoped ledger,
 * queued-window render" proven at the protocol level, three planes:
 *
 *   1. THE QUEUED WINDOW (pi_bridge.go / queued_window_suite_test.go):
 *      a prompt arriving while the child is BUSY enters the delivery
 *      ledger in the QUEUED state - the queued flag RIDES the ledger
 *      row (LEDGERED/ADMITTED, the harness-agnostic shape both legs
 *      serve) - so the platform view renders the queued truth for the
 *      WHOLE window (the render-during-gap invariant QueuedVisibility;
 *      the pre-#2319 blindness: the admission's settle-wait outlived
 *      its budget inside the window and the row went FAILED - the
 *      view held a dead row, not a queued truth). At the boundary
 *      (agent_settled) the whole window flushes as user entries in
 *      ARRIVAL order (the window is a FIFO queue; a re-drive
 *      re-arrives at its wake-retry position) - exactly-once per
 *      harness message id within
 *      the generation (ExactlyOnceWithinGeneration - #2319's
 *      six-copy delivery class), across as many turns as the window
 *      spans (OrderAcrossWindow - the owner's multi-turn
 *      order-preservation assertion).
 *   2. THE GENERATION-SCOPED LEDGER (pi_bridge_dedupe.go,
 *      bridgeDedupeState): a child restart bumps the generation and
 *      CLEARS the ledger (dedupeLedgerFor resets on any generation
 *      change) - a stale key can never swallow a post-respawn
 *      re-drive (the LOST-message anti-pattern). LedgerScoped pins
 *      the scope itself; PostBumpRedriveDelivers pins the bridge:
 *      every key admitted in an older generation and not yet landed
 *      in the current one EVENTUALLY re-lands (a re-drive re-prompts;
 *      nothing dies silently behind a retained key).
 *   3. THE RECONNECT REPLAY (the 2026-12-15 tear - the ABI Events
 *      lane torn mid-stream): a stream tear drops the WHOLE in-flight
 *      window (every delivered-but-unapplied event - the lane's
 *      frames die with the connection), the broker's replay ring
 *      retains them, and the reconnect re-queues from the cursor.
 *      NoLossAcrossTear: every minted event is eventually applied -
 *      no loss across the tear. ApplyMonotone: the consumer's apply
 *      log stays FIFO-id-ordered ACROSS tears (the #2275 contract
 *      extends over the reconnect).
 *
 * Modeling premises (documented bounds, each mirroring production):
 *   - Disruptions are BOUNDED: at most MaxRestarts child restarts and
 *     MaxTears stream tears per behavior (restartsLeft / tearsLeft) -
 *     the environment assumption under which the liveness claims are
 *     made: unbounded disruption starves every protocol (the same
 *     role the lostIds one-loss bound plays for the ack retry); the
 *     production mirror is the B6 contract's bounded 5x
 *     disconnect/reconnect cycles.
 *   - The tear is WHOLE-WINDOW: everything in flight drops together
 *     (a torn lane loses every unacked frame, not an arbitrary
 *     subset) - a partial-drop tear would let the consumer apply a
 *     high id ahead of a torn low one, an artifact the production
 *     stream cannot produce (the replay ring serves since-cursor).
 *   - Deliveries HALT while the stream is down (streamUp): no new
 *     frame crosses a dead lane; the reconnect replays BEFORE new
 *     work flows - the since-cursor discipline.
 *   - The prompt plane models the WINDOW path: prompts arrive against
 *     a busy child (the idle-session direct-execution path is the
 *     trivial no-window case, out of scope). The event plane is
 *     unchanged from the pre-#2319 model.
 *   - The dedupe key IS the harness message id (one id space per
 *     plane: event ids from nextId, prompt keys from nextMsg).
 *
 * Scope note (tsk-level-seasoning-seizes, PR #2745). The model's
 * "queued" row is the agentd ledger row while pi holds the prompt in
 * its in-memory queue. Since that change the row stays LEDGERED (held)
 * for the whole window and reaches ADMITTED only once pi has persisted
 * the user entry; a deduped repeat no longer admits unless its first
 * forward STARTED a run. That narrows the code to the model's own
 * abstraction (queued until the boundary lands it, then delivered) and
 * leaves every invariant here unchanged. NOT modeled, pinned by tests
 * instead: the outbox's removal on admission, the held-row re-drive
 * (2 s -> 60 s backoff, 24 h horizon, sweep exemption), the abort's
 * clear_queue -> abort -> clear_queue drain and its re-queue (order,
 * retry against a fresh child, the bridge's drained-key carry-over),
 * the pause-mode AbortHold, and the reap/fleet-cap guard on a child
 * holding queued input. The pins: pkg/agent/pi/abort_requeue_test.go,
 * cmd/workspace-agentd/pi_abort_requeue_test.go, pi_queue_hold_test.go,
 * sessionstate/held_admission_test.go, queued_window_suite_test.go.
 ***************************************************************************)

EXTENDS Naturals, Sequences

\* DEFENSE switches (both TRUE in MC_SessionPropagation.cfg). Each FALSE
\* value is a born-red mutation from the README's table, committed so the
\* lane re-checks that the guard stays load-bearing (spec/tla/negatives.tsv):
\*   KeyedDedupe = FALSE       MutK, NEG_NoKeyedDedupe.cfg -> ExactlyOnceWithinGeneration
\*   BumpResetsLedger = FALSE  MutG, NEG_BumpKeepsLedger.cfg -> PostBumpRedriveDelivers
CONSTANTS KeyedDedupe, BumpResetsLedger

Event == [id: Nat, busy: BOOLEAN]

\* A delivery-ledger row for one prompt key: the QUEUED state renders
\* while the window is open, DELIVERED is the terminal state the row
\* leaves at the boundary. No third state - a FAILED row is the
\* pre-#2319 blindness and cannot be minted (QueuedVisibility's arm).
LedgerRow == [key: Nat, state: {"queued", "delivered"}, gen: Nat]

\* One landing: the (generation, key, arrival-seq) triple appended to
\* landLog at the boundary flush. landLog is the append-only user-entry
\* history the exactly-once and order invariants read. seq is the
\* window-arrival stamp: the position the key took when it ENTERED the
\* current generation's queue (fresh admission or re-drive arrival) -
\* the FIFO contract is ARRIVAL order (pi's queue delivers in queue
\* order; a re-drive re-arrives when the wake layer re-sends it, after
\* whatever the window already holds - numeric key order is NOT the
\* contract across a re-drive).
Landing == [gen: Nat, key: Nat, seq: Nat]

\* One admission: the (generation, key) pair stamped into admittedPairs
\* when a key enters the CURRENT generation's ledger (fresh or re-drive).
Admission == [gen: Nat, key: Nat]

\* The bounds the cfg's StateConstraint enforces (the checked prefix of
\* the id spaces - event ids and prompt keys 1..2, generations 0..2).
MaxEventId == 2
MaxMsgId == 2
MaxRestarts == 1
MaxTears == 1

VARIABLES childBusy,    \* the harness child's busy truth
          aggBusy,      \* the agentd aggregator cell
          nextId,       \* the event-id mint
          pending,      \* the queue: events not yet delivered
          delivered,    \* events delivered to the consumer
          emitted,      \* HISTORY: every event record ever minted - the
                        \* write-once ledger PayloadImmutable checks the
                        \* queue against (the payload minted at emit is
                        \* the payload that rides, never a later consult)
          consumedIds,  \* the dedup set: ids whose effect is applied
          ackedIds,     \* ids whose ACK reached the sender - the no-op
                        \* consume of a redelivery IS the ack (#2257's fix
                        \* semantics: the retry loop TERMINATES)
          lostIds,      \* ids whose ack was lost ONCE already - the bound
                        \* that makes the retry terminate: each event's
                        \* ack may be lost at most one time, after which
                        \* the no-op-as-ack sticks (the README's "one
                        \* lost-ack retry" semantics, now structural)
          feBusy,       \* the frontend's view (the applied projection)
          armed,        \* the restart-armed flag
          generation,   \* the child GENERATION (bumped by every restart;
                        \* the bridgeDedupeState scope)
          restartsLeft, \* the disruption bound: restarts remaining
          tearsLeft,    \* the disruption bound: stream tears remaining
          streamUp,     \* the consumer stream's liveness (down between a
                        \* tear and its reconnect)
          qPending,     \* the QUEUED WINDOW: the FIFO sequence of queued
                        \* arrival stamps [key, seq] awaiting the boundary
                        \* (child busy) - delivered in exactly this order
          qSeq,         \* the window-arrival counter (per generation;
                        \* reset on bump) stamping each queue entry
          ledger,       \* the delivery ledger: one row per admitted key
                        \* in the CURRENT generation (cleared on bump)
          nextMsg,      \* the prompt-key mint (the harness message id)
          landLog,      \* HISTORY: the (gen, key) landing sequence - the
                        \* user-entry log the exactly-once and order
                        \* invariants read
          admittedPairs,\* HISTORY: every (gen, key) admission ever - the
                        \* cross-generation memory the re-drive reads
                        \* (the ledger itself is generation-scoped and
                        \* clears on bump; this log does not)
          torn,         \* events lost IN FLIGHT by a stream tear,
                        \* awaiting the reconnect replay
          applyLog      \* HISTORY: the consumer's applied-id sequence -
                        \* the FIFO order contract made observable

vars == <<childBusy, aggBusy, nextId, pending, delivered, emitted,
          consumedIds, ackedIds, lostIds, feBusy, armed,
          generation, restartsLeft, tearsLeft, streamUp,
          qPending, qSeq, ledger, nextMsg, landLog, admittedPairs,
          torn, applyLog>>

\* UNCHANGED groups - one per plane, composed so each action names its
\* untouched planes once (a missed variable is a spec bug; the grouping
\* keeps every action's UNCHANGED total over vars).
unchEvent   == <<nextId, pending, delivered, emitted, consumedIds, ackedIds, lostIds, feBusy>>
unchPrompt  == <<generation, qPending, qSeq, ledger, nextMsg, landLog, admittedPairs>>
unchStream  == <<torn, applyLog, streamUp, tearsLeft>>
unchRestart == <<armed, restartsLeft>>

IdsOf(S) == {e.id : e \in S}

\* The ledger's admitted keys (the live generation scope).
LedgerKeysNow == {r.key : r \in ledger}

\* The queued window's keys, index-enumerated (TLC cannot enumerate a
\* sequence value as a quantifier bound).
QKeys == {qPending[i].key : i \in 1..Len(qPending)}

\* The landing history as a set; the keys landed in the CURRENT gen.
LandedSet == {landLog[i] : i \in 1..Len(landLog)}
LandedNowKeys == {p.key : p \in {q \in LandedSet : q.gen = generation}}

\* CONTRACT-stale keys: admitted in an older generation, never landed
\* in the current one. The re-drive's obligations are stated over THIS
\* set (PostBumpRedriveDelivers); the ACTION narrows it by the live
\* ledger (a key already re-admitted and queued in the current window
\* is in flight - re-picking it would stutter, and WF over a
\* stuttering action is unsatisfiable).
StaleKeys == {p.key : p \in {q \in admittedPairs : q.gen < generation}} \ LandedNowKeys

\* The boundary flush lands the queued window in ARRIVAL order - the
\* queue is the FIFO window (a sequence of keyed arrival stamps), and
\* the flush maps it position-for-position onto landLog.
RECURSIVE FlushLandings(_, _)
FlushLandings(q, g) == IF q = <<>> THEN <<>>
                       ELSE <<[gen |-> g, key |-> Head(q).key, seq |-> Head(q).seq]>>
                            \o FlushLandings(Tail(q), g)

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
        /\ generation = 0
        /\ restartsLeft = MaxRestarts
        /\ tearsLeft    = MaxTears
        /\ streamUp   = TRUE
        /\ qPending   = <<>>
        /\ qSeq       = 0
        /\ ledger     = {}
        /\ nextMsg    = 0
        /\ landLog    = <<>>
        /\ admittedPairs = {}
        /\ torn       = {}
        /\ applyLog   = <<>>

\* --- the harness event surface -------------------------------------------

\* agent_start: busy stamps TRUE (idempotent re-starts keep the episode).
AgentStart == /\ childBusy' = TRUE
              /\ aggBusy'   = TRUE
              /\ UNCHANGED << unchEvent, unchPrompt, unchStream, unchRestart >>

\* agent_end: one run closes; NOT idle - the settle contract. Pure stutter.
AgentEnd == UNCHANGED vars

\* agent_settled: the ONLY idle transition - AND the window boundary.
\* The settle crosses the boundary: the whole queued window flushes as
\* user entries IN ARRIVAL ORDER (pi's documented semantics - batched
\* at ONE boundary, each queued prompt its own entry, in queue order;
\* the queue IS the arrival sequence, and a re-drive re-arrives at its
\* wake-retry position), each landing appending (gen, key, seq) to
\* landLog and flipping its ledger row to the DELIVERED terminal state.
\* Exactly-once per key per generation and the FIFO order are this
\* step's direct consequences.
AgentSettled == /\ childBusy = TRUE
                /\ childBusy' = FALSE
                /\ aggBusy'   = FALSE
                /\ qPending'  = <<>>
                /\ ledger'    = (ledger \ {r \in ledger : r.key \in QKeys})
                                \cup {[key |-> qPending[i].key, state |-> "delivered", gen |-> generation] : i \in 1..Len(qPending)}
                /\ landLog'   = landLog \o FlushLandings(qPending, generation)
                /\ UNCHANGED << unchEvent, unchStream, unchRestart, generation, qSeq, nextMsg, admittedPairs >>

\* --- emission and the at-least-once queue ---------------------------------

\* The turn-end emission: the event's payload is the aggregator's busy
\* SNAPSHOTTED NOW (never a later consult - the #2223 shape). The
\* minted record enters BOTH the queue and the emitted history in the
\* same step - byte-identical - so PayloadImmutable can check every
\* queued/delivered/torn copy against the mint.
EmitTurnEnd == /\ nextId' = nextId + 1
               /\ pending' = pending \cup {[id |-> nextId + 1, busy |-> aggBusy]}
               /\ emitted'  = emitted  \cup {[id |-> nextId + 1, busy |-> aggBusy]}
               /\ UNCHANGED << childBusy, aggBusy, delivered, consumedIds, ackedIds, lostIds, feBusy, unchPrompt, unchStream, unchRestart >>

\* At-least-once delivery, FIFO discipline (the outbox's order): the
\* lowest-id pending event delivers first. Retries re-queue at their
\* original position (the id is stable) - a redelivered consumed event
\* can jump ahead of new work exactly as the live #2257 churn did, but
\* the loss is bounded once per id (lostIds), so after the one retry the
\* ack sticks and every unconsumed event eventually becomes the head:
\* no starvation under WF(Deliver) - the retry-starvation lasso of the
\* UNBOUNDED-loss model is exactly what the bound eliminates.
\* Gated on streamUp: a torn lane delivers nothing (the tear drops the
\* in-flight window; the reconnect replays BEFORE new work flows - the
\* since-cursor discipline).
Deliver == /\ streamUp
           /\ pending # {}
           /\ LET e == CHOOSE x \in pending : \A y \in pending : x.id \leq y.id
              IN /\ delivered' = delivered \cup {e}
                 /\ pending'   = pending \ {e}
                 /\ UNCHANGED << childBusy, aggBusy, nextId, emitted, consumedIds, ackedIds, lostIds, feBusy, unchPrompt, unchRestart, torn, applyLog, streamUp, tearsLeft >>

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
    /\ UNCHANGED << childBusy, aggBusy, nextId, pending, delivered, emitted, consumedIds, feBusy, unchPrompt, unchStream, unchRestart >>

\* The #2257 shape: a LOST ACK re-queues an already-consumed event. The
\* retry flows back through FIFO Deliver; the consumer's no-op on the
\* consumed id ACKS it (below) - the retry loop terminates after the one
\* lost-ack retry (bounded per event by the lostIds bound above).
Redeliver == \E e \in delivered :
    /\ e.id \in consumedIds
    /\ e.id \notin ackedIds
    /\ pending' = pending \cup {e}
    /\ UNCHANGED << childBusy, aggBusy, nextId, delivered, emitted, consumedIds, ackedIds, lostIds, feBusy, unchPrompt, unchStream, unchRestart >>

\* The idempotent consumer, both arms ACK, in the delivery's FIFO
\* order: the consumer applies the delivered stream in order (the
\* replay-ordering contract - #2275's TestSSEReplayOrdering class),
\* so the lowest-id unacked event the consumer HOLDS is always next
\* (a torn event left `delivered` with the lane - the consumer holds
\* nothing of it until the reconnect replays it; torn and delivered
\* are disjoint by construction, so no torn-marker guard is needed
\* here). A low-id event can never apply after a
\* higher-id one - the projection is monotone in the id order, which
\* is exactly what FeConsistent and ApplyMonotone pin (checked as
\* INVARIANTS, not pruned as constraints).
\*  - an UNCONSUMED event applies its snapshot to the projection,
\*    appends its id to applyLog, then acks;
\*  - a CONSUMED-but-unacked event (a redelivery after LoseAck) applies
\*    NOTHING - the exactly-once effect - and its no-op IS the ack that
\*    ends the retry loop (#2257's fix: the dedup no-op terminates the
\*    retries).
Consume == LET unacked == {f \in delivered : f.id \notin ackedIds}
           IN /\ unacked # {}
              /\ LET e == CHOOSE x \in unacked : \A y \in unacked : x.id \leq y.id
                 IN IF e.id \in consumedIds
                    THEN /\ ackedIds'  = ackedIds \cup {e.id}
                         /\ UNCHANGED << childBusy, aggBusy, nextId, pending, delivered, emitted, consumedIds, lostIds, feBusy, unchPrompt, unchRestart, torn, applyLog, streamUp, tearsLeft >>
                    ELSE /\ consumedIds' = consumedIds \cup {e.id}
                         /\ ackedIds'    = ackedIds \cup {e.id}
                         /\ feBusy'      = e.busy
                         /\ applyLog'    = applyLog \o <<e.id>>
                         /\ UNCHANGED << childBusy, aggBusy, nextId, pending, delivered, emitted, lostIds, unchPrompt, unchRestart, torn, streamUp, tearsLeft >>

\* --- the queued window: admission and the keyed dedupe --------------------

\* A prompt arrives against the BUSY child: the window opens. The key
\* (the harness message id) is admitted into the CURRENT generation's
\* ledger with the QUEUED state - the queued flag rides the row and the
\* platform view renders it for the whole window (QueuedVisibility).
\* The admission is also stamped into admittedPairs - the cross-
\* generation memory that survives the ledger reset and from which the
\* post-bump re-drive obligation is computed.
AdmitPrompt == /\ childBusy = TRUE
               /\ nextMsg' = nextMsg + 1
               /\ qSeq' = qSeq + 1
               /\ LET k == nextMsg'
                  IN /\ qPending' = Append(qPending, [key |-> k, seq |-> qSeq + 1])
                     /\ ledger' = ledger \cup {[key |-> k, state |-> "queued", gen |-> generation]}
                     /\ admittedPairs' = admittedPairs \cup {[gen |-> generation, key |-> k]}
                     /\ UNCHANGED << childBusy, aggBusy, unchEvent, unchStream, unchRestart, generation, landLog >>

\* The #2319 keyed-admission no-op (the six-copy fix): the SAME harness
\* message id re-delivered while its key is live in the current
\* generation's ledger answers the synthetic "handled" envelope - the
\* child never sees it, NO queue entry, NO second landing. A pure
\* stutter BY CONSTRUCTION (that is the fix's semantics: the duplicate
\* collapses to nothing). Mutation MutK replaces this body with a
\* re-admission and reddens ExactlyOnceWithinGeneration +
\* LedgerWellFormed - the pin that the ledger guard is load-bearing.
DedupeNoOp == \E k \in LedgerKeysNow :
                IF KeyedDedupe
                THEN UNCHANGED vars
                ELSE \* MutK: the duplicate is re-admitted into the window
                     /\ childBusy = TRUE
                     /\ qSeq' = qSeq + 1
                     /\ qPending' = Append(qPending, [key |-> k, seq |-> qSeq + 1])
                     /\ ledger' = ledger \cup {[key |-> k, state |-> "queued", gen |-> generation]}
                     /\ admittedPairs' = admittedPairs \cup {[gen |-> generation, key |-> k]}
                     /\ UNCHANGED << childBusy, aggBusy, unchEvent, unchStream, unchRestart, generation, nextMsg, landLog >>

\* The post-bump RE-DRIVE (the bridgeDedupeState contract's teeth): the
\* wake layer re-sends a command whose key was admitted in an OLDER
\* generation and has not landed in the current one - the queued prompt
\* that died with its child, or the completed delivery whose key a
\* duplicate wake re-carries. The reset ledger admits it FRESH (a
\* re-drive re-prompts; the stale key can never swallow it). The action
\* picks the lowest selectable stale key - selectable excludes keys
\* already re-admitted into the current window (they are in flight;
\* their landing is owned by the flush WF, and WF over a stuttering
\* re-drive would be unsatisfiable) - and is UNGATED by child busy: the
\* re-drive is the wake layer's delivery-pipeline action, not the
\* child's scheduler - gating it on busy would let a start/settle cycle
\* dodge WF forever (the enabled-flicker lasso TLC found), while the
\* ungated admission is delivered by the next boundary's flush.
RedriveStale == /\ LET selectable == {p.key : p \in {q \in admittedPairs :
                                                        /\ q.gen < generation
                                                        /\ q.key \notin LandedNowKeys
                                                        /\ q.key \notin LedgerKeysNow}}
                   IN selectable # {}
                      /\ LET k == CHOOSE x \in selectable : \A y \in selectable : x \leq y
                         IN /\ qSeq' = qSeq + 1
                            /\ qPending' = Append(qPending, [key |-> k, seq |-> qSeq + 1])
                            /\ ledger' = ledger \cup {[key |-> k, state |-> "queued", gen |-> generation]}
                            /\ admittedPairs' = admittedPairs \cup {[gen |-> generation, key |-> k]}
                            /\ UNCHANGED << childBusy, aggBusy, unchEvent, unchStream, unchRestart, generation, nextMsg, landLog >>

\* --- the reconnect replay: the 2026-12-15 tear ----------------------------

\* The stream tear (the ABI Events lane torn mid-stream): the WHOLE
\* in-flight window - every delivered-but-unconsumed event - drops
\* with the connection (a torn lane loses every unacked frame; a
\* partial drop would let a high id apply ahead of a torn low one, an
\* artifact the production since-cursor replay cannot produce). The
\* drop is REAL: the consumer's copies die with the lane (delivered'
\* = delivered \ inFlight) - a MARKER-only tear would leave the event
\* reachable through `delivered` and a silent-drop reconnect would
\* lose NOTHING (the NoLossAcrossTear check would be toothless; the
\* honest shape is what makes MutT a born-red pin). The broker's
\* replay ring retains the records (torn keeps the byte-identical
\* copies - PayloadImmutable reads them). The tear may strike an
\* EMPTY window (the pure disconnect). Bounded: at most MaxTears per
\* behavior (the B6 contract's bounded disconnect/reconnect cycles).
\* Deliveries halt while the lane is down (Deliver's streamUp guard);
\* the torn events wait for the replay ring.
TearStream == /\ tearsLeft > 0
              /\ streamUp
              /\ LET inFlight == {e \in delivered : e.id \notin consumedIds /\ e \notin torn}
                 IN /\ torn' = torn \cup inFlight
                    /\ delivered' = delivered \ inFlight
                    /\ tearsLeft' = tearsLeft - 1
                    /\ streamUp' = FALSE
                    /\ UNCHANGED << childBusy, aggBusy, nextId, pending, emitted, consumedIds, ackedIds, lostIds, feBusy, unchRestart, unchPrompt, applyLog >>

\* The reconnect: the consumer returns with its cursor; the replay ring
\* re-serves EVERYTHING torn (since-cursor) back into the queue and the
\* stream resumes. The re-queued events flow through FIFO Deliver and
\* the idempotent consumer - no loss across the tear, the FIFO id
\* contract intact ACROSS the tear (ApplyMonotone).
ReplayTorn == /\ ~streamUp
              /\ pending' = pending \cup torn
              /\ torn' = {}
              /\ streamUp' = TRUE
              /\ UNCHANGED << childBusy, aggBusy, nextId, delivered, emitted, consumedIds, ackedIds, lostIds, feBusy, unchRestart, unchPrompt, applyLog, tearsLeft >>

\* --- the restart machinery ------------------------------------------------

\* The arm: a restart DECISION consumes one unit of the disruption
\* bound (MaxRestarts) - the environment assumption under which the
\* post-bump liveness is claimed (unbounded restarts starve every
\* protocol; production's mirror is the platform's bounded
\* suspension/restart ladder).
Arm == /\ armed = FALSE
       /\ restartsLeft > 0
       /\ armed' = TRUE
       /\ restartsLeft' = restartsLeft - 1
       /\ UNCHANGED << childBusy, aggBusy, unchEvent, unchPrompt, unchStream >>

\* The executed restart: the child generation resets (busy dies with the
\* dead child) - and the AGGREGATOR IS LEFT STALE (it held busy=TRUE from
\* the turn the child was running when the restart killed it). The arm
\* clears; the poll closes the gap. This is the state that makes
\* PollReconcile reachable: aggBusy=TRUE while the freshly-started child
\* is idle.
\* THE #2319 bridgeDedupeState CONTRACT (pi_bridge_dedupe.go,
\* dedupeLedgerFor): the generation bump RESETS the session's delivery
\* ledger (ledger' = {}) - the retained keys were evidence the OLD
\* generation's child held the queued prompts they key; the new
\* generation never inherited them, so its first request starts a fresh
\* ledger and a re-drive re-prompts (PostBumpRedriveDelivers). The
\* queued window dies with the child (qPending' = {} - a prompt that
\* died queued is never silently swallowed by a stale key; its row dies
\* with the ledger and the re-drive re-admits it). Mutation MutG
\* removes ONLY the ledger reset and reddens LedgerScoped,
\* LedgerWellFormed, QueuedVisibility AND PostBumpRedriveDelivers.
Execute == /\ armed = TRUE
           /\ armed'    = FALSE
           /\ childBusy' = FALSE
           /\ aggBusy'   = aggBusy
           /\ generation' = generation + 1
           /\ ledger'  = IF BumpResetsLedger THEN {} ELSE ledger   \* MutG keeps it
           /\ qPending' = <<>>
           /\ qSeq' = 0
           /\ UNCHANGED << aggBusy, nextId, pending, delivered, emitted, consumedIds, ackedIds, lostIds, feBusy, unchStream, nextMsg, landLog, admittedPairs, restartsLeft >>

\* The corroboration poll: the aggregator reconciles to the child's live
\* truth (the restart-gap heal; isStreaming authoritative).
PollReconcile == /\ aggBusy # childBusy
                 /\ aggBusy' = childBusy
                 /\ UNCHANGED << childBusy, unchEvent, unchPrompt, unchStream, unchRestart >>

Next == \/ AgentStart
        \/ AgentEnd
        \/ AgentSettled
        \/ EmitTurnEnd
        \/ Deliver
        \/ Redeliver
        \/ LoseAck
        \/ Consume
        \/ AdmitPrompt
        \/ DedupeNoOp
        \/ RedriveStale
        \/ TearStream
        \/ ReplayTorn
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
\* re-enters pending - pending and delivered may overlap after a retry.
\* `delivered` is the consumer's HELD log, not an append-only history:
\* events join it at delivery, and the stream tear removes ONLY the
\* UNCONSUMED in-flight copies (their frames died with the lane - see
\* TearStream), so a CONSUMED event never leaves and consumedIds being
\* a subset of IdsOf(delivered) is structural even across the tear.
\* The exactly-once EFFECT is structural: Consume applies only ids not
\* in consumedIds, so a redelivered event has no enabled application,
\* at any multiplicity.
QueueSanity == consumedIds \subseteq IdsOf(delivered)

\* Event payloads are immutable after emission: every record in the
\* queue, the delivery log, or the torn set is byte-identical to the
\* record the mint wrote at emit (the emitted history). A
\* Deliver/Redeliver/Consume/ReplayTorn rewrite that re-derives the
\* payload from the CURRENT aggregator - the #2223 later-consult shape -
\* mints a record the history never saw, and this FAILS (falsifiable:
\* mutation MutD below).
PayloadImmutable == (pending \cup delivered \cup torn) \subseteq emitted

TypeOK == /\ pending \subseteq Event
          /\ delivered \subseteq Event
          /\ emitted \subseteq Event
          /\ torn \subseteq Event
          /\ nextId \in Nat
          /\ nextMsg \in Nat
          /\ generation \in Nat
          /\ restartsLeft \in Nat
          /\ tearsLeft \in Nat
          /\ streamUp \in BOOLEAN
          /\ qPending \in Seq([key: Nat, seq: Nat])
          /\ qSeq \in Nat
          /\ ledger \subseteq LedgerRow
          /\ landLog \in Seq(Landing)
          /\ admittedPairs \subseteq Admission
          /\ applyLog \in Seq(Nat)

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

\* --- the #2319 protocol invariants ----------------------------------------

\* The generation scope itself (the bridgeDedupeState reset): every row
\* in the live ledger was minted by the CURRENT generation. A bump that
\* fails to clear (mutation MutG) leaves old-gen rows observable here.
LedgerScoped == \A r \in ledger : r.gen = generation

\* The ledger row is the delivery truth, one row per key, never a
\* duplicate sibling (the six-copy class's row-shape):
\*   - queued   <=> the key awaits the boundary (in the window);
\*   - delivered <=> the key has landed in the current generation.
\* A rewrite that re-admits a live key (MutK) mints a second row and
\* fails arm 1; a flush that leaves the row queued (the stale-flag
\* mutant) fails arm 2.
LedgerWellFormed ==
    /\ \A r \in ledger : \A s \in ledger : r.key = s.key => r = s
    /\ \A r \in ledger : (r.state = "queued") <=> r.key \in QKeys
    /\ \A r \in ledger : (r.state = "delivered") <=> r.key \in LandedNowKeys

\* RENDER-DURING-GAP (the queued-window blindness incident): while a
\* message waits in the window, its row EXISTS and reads "queued" in
\* the current generation - the platform view renders the queued truth
\* for the whole gap. The pre-#2319 shape - the admission's settle-wait
\* outliving its budget inside the window, the row going FAILED (a dead
\* row, not a queued truth) - has no mintable state: mutation MutQ
\* writes the "failed" row and reddens this (and TypeOK). Arm 2 keeps
\* the queued flag honest across the boundary: no row claims queued
\* after its key left the window (the distinguishable-from-terminal
\* half of the render contract).
QueuedVisibility ==
    /\ \A i \in 1..Len(qPending) :
         \E r \in ledger : r.key = qPending[i].key /\ r.gen = generation /\ r.state = "queued"
    /\ \A r \in ledger : r.state = "queued" => r.key \in QKeys

\* EXACTLY-ONCE PER HARNESS MESSAGE ID, per generation (#2319's
\* six-copy delivery): no key lands twice within one generation. The
\* keyed admission is the guard (DedupeNoOp); mutation MutK - the
\* duplicate re-admitted instead of no-op'd - lands the key twice and
\* reddens this. Across generations the key MAY land again (the
\* generation-scoped reset IS the contract - PostBumpRedriveDelivers).
ExactlyOnceWithinGeneration ==
    \A i, j \in 1..Len(landLog) :
        (i # j /\ landLog[i].gen = landLog[j].gen) => landLog[i].key # landLog[j].key

\* MULTI-TURN ACCUMULATION (the owner's order-preservation assertion):
\* the queued window spanning 2+ turns delivers in ARRIVAL order - the
\* FIFO contract. Within one generation the landing log is strictly
\* increasing in each landing's window-arrival stamp (seq): every
\* landing comes from a boundary flush, and the flush lands the queue
\* position-for-position (FlushLandings), whether the window
\* accumulated across one boundary or many, and whether the queue
\* holds fresh admissions or a re-drive's re-arrival. Mutation MutF
\* (the flush landing in reverse order) reddens this.
OrderAcrossWindow ==
    \A i, j \in 1..Len(landLog) :
        (i < j /\ landLog[i].gen = landLog[j].gen) => landLog[i].seq < landLog[j].seq

\* THE FIFO ID CONTRACT EXTENDS ACROSS TEARS (#2275 over the
\* reconnect): the consumer's apply log is strictly id-increasing -
\* the tear+replay machinery (whole-window drop, deliveries halted
\* while down, since-cursor re-queue, FIFO Deliver) preserves the
\* order the pre-tear stream had. Mutation MutR (an unordered consume)
\* reddens this exactly as it reddens FeConsistent.
ApplyMonotone == \A i, j \in 1..Len(applyLog) : i < j => applyLog[i] < applyLog[j]

-----------------------------------------------------------------------------

(************************ LIVENESS ******************************************)

Fairness == /\ WF_vars(AgentStart)
            /\ WF_vars(AgentSettled)
            /\ WF_vars(Deliver)
            /\ WF_vars(Consume)
            /\ WF_vars(Execute)
            /\ WF_vars(ReplayTorn)
            /\ WF_vars(RedriveStale)

StateConstraint == nextId < 3 /\ nextMsg < 3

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

\* NO LOSS ACROSS THE TEAR (the 2026-12-15 incident class): every minted
\* event is EVENTUALLY APPLIED - the tear may drop the in-flight window,
\* but the replay ring retains it and the reconnect (WF over ReplayTorn,
\* the bounded-tears premise) re-queues it; the FIFO drain then applies
\* it. The silent-drop mutant (MutT - the reconnect that discards torn)
\* reddens this.
NoLossAcrossTear ==
    \A id \in 1..MaxEventId :
        []((\E e \in emitted : e.id = id) => <> (id \in consumedIds))

\* A POST-BUMP RE-DRIVE ALWAYS RE-DELIVERS (the bridgeDedupeState
\* contract - the LOST-message anti-pattern): every key admitted in an
\* older generation and not yet landed in the current one EVENTUALLY
\* LANDS in the current generation. The reset ledger (Execute) means
\* the re-drive is never behind a retained key; the fairness chain
\* (WF AgentStart -> RedriveStale -> AgentSettled) completes it within
\* the bounded-restarts premise. Mutation MutG - the bump that does NOT
\* clear the ledger - leaves the stale key permanently behind the
\* retained-key no-op: the re-drive can never select it, it never
\* lands, and this reddens (together with LedgerScoped).
PostBumpRedriveDelivers ==
    \A k \in 1..MaxMsgId :
        []((k \in StaleKeys) => <> (k \in LandedNowKeys))

=============================================================================
