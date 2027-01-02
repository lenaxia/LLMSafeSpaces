------------------------- MODULE ImageBuildLifecycle -------------------------
(***************************************************************************
 * Provider-agnostic BUILD LIFECYCLE of the LLMSafeSpaces image factory
 * (image-factory design 01-design.md §7; story S0). The state machine of
 * api/internal/imagefactory/buildsvc is THIS module's core actions with the
 * same guards: a change to the lifecycle changes this model first
 * (spec/tla/README.md, "ImageBuildLifecycle.tla" - the action -> code map
 * and the trace -> conformance-case map live there).
 *
 * Actors:
 *   core     - the API: dispatch-before-commit, guarded DB transitions,
 *              the multi-arch verification gate, cancel, deadline, the
 *              reconciler (poll) and the callback handler (push).
 *   backend  - one provider build per BuildID: per-arch builds, a merge
 *              that writes the content-addressed (immutable) tag's index,
 *              its own stop / timeout.
 *   registry - ONE content tag (all builds share the content key, the
 *              worst case: coalescing raced, retries, adopt-existing).
 *   channel  - callback messages: lossy, duplicating, reordering.
 *
 * Constants select the provider shape and the core's defenses, so the
 * same module proves the design AND demonstrates the bugs it removes:
 *   Push, Poll        completion modes offered by the provider
 *   Strict            dispatch idempotency (one backend run per BuildID)
 *   Deadline          core enforces a max build duration
 *   Adopt             core adopts an existing complete tag before dispatch
 *   FaultyProvider    backend may report success after pushing ONE arch or
 *                     none (a provider that breaks the multi-arch contract)
 *   VerifyGate        core verifies the index has every arch before success
 *   Guarded           terminal transitions are WHERE status IN (non-terminal)
 ***************************************************************************)
EXTENDS Naturals, FiniteSets, TLC

CONSTANTS Builds, Arches, MaxCrashes,
          Push, Poll, Strict, Deadline, Adopt, FaultyProvider, VerifyGate, Guarded

NoIndex == [ex |-> FALSE, p |-> {}]
Idx(P) == [ex |-> TRUE, p |-> P]
Complete == Idx(Arches)
Terminal == {"succeeded", "failed", "cancelled", "timed_out"}
InFlight == {"dispatched", "verifying"}
BeTerminal == {"succeeded", "failed", "stopped"}
\* Dispatch attempts per BuildID the model explores (the first call plus one
\* retry / backend quirk). Strict providers absorb the retry (idempotency
\* token = BuildID), OutcomeOnly ones may start a second run.
MaxDispatchCalls == 2

VARIABLES
  core,      \* [Builds -> {"none","dispatching","abandoned"} \cup InFlight \cup Terminal]
  runs,      \* [Builds -> 0..MaxDispatchCalls]  backend builds started for the BuildID
  be,        \* [Builds -> {"idle","running"} \cup BeTerminal]
  arch,      \* [Builds -> [Arches -> {"pending","pushed","failed"}]]
  stopReq,   \* [Builds -> BOOLEAN]  StopBuild issued
  reg,       \* the tag's index: NoIndex, or Idx(platforms) (immutable once set)
  regUp,     \* registry readable by the API
  msgs,      \* set of callback messages [b, o]; delivery does not consume (dupes)
  sent,      \* [Builds -> BOOLEAN]  backend has emitted its callback
  published, \* [Builds -> 0..2]  times image_ref was written for the build
  wsRefs,    \* builds whose image_ref some workspace launched with
  up,        \* API process up
  crashes

vars == <<core, runs, be, arch, stopReq, reg, regUp, msgs, sent, published,
          wsRefs, up, crashes>>

Outcome == {"succeeded", "failed", "stopped"}

TypeOK ==
  /\ core \in [Builds -> {"none","dispatching","abandoned"} \cup InFlight \cup Terminal]
  /\ runs \in [Builds -> 0..MaxDispatchCalls]
  /\ be \in [Builds -> {"idle","running"} \cup BeTerminal]
  /\ arch \in [Builds -> [Arches -> {"pending","pushed","failed"}]]
  /\ stopReq \in [Builds -> BOOLEAN]
  /\ reg \in [ex : BOOLEAN, p : SUBSET Arches]
  /\ regUp \in BOOLEAN
  /\ msgs \subseteq [b : Builds, o : Outcome]
  /\ sent \in [Builds -> BOOLEAN]
  /\ published \in [Builds -> 0..2]
  /\ wsRefs \subseteq Builds
  /\ up \in BOOLEAN
  /\ crashes \in 0..MaxCrashes

Init ==
  /\ core = [b \in Builds |-> "none"]
  /\ runs = [b \in Builds |-> 0]
  /\ be = [b \in Builds |-> "idle"]
  /\ arch = [b \in Builds |-> [a \in Arches |-> "pending"]]
  /\ stopReq = [b \in Builds |-> FALSE]
  /\ reg = NoIndex
  /\ regUp = TRUE
  /\ msgs = {}
  /\ sent = [b \in Builds |-> FALSE]
  /\ published = [b \in Builds |-> 0]
  /\ wsRefs = {}
  /\ up = TRUE
  /\ crashes = 0

Publish(b) == published' = [published EXCEPT ![b] = @ + 1]

(* ------------------------------- core --------------------------------- *)

\* A save request picks a fresh BuildID and calls provider.Dispatch BEFORE
\* the DB commit (0046 #17). The row does not exist yet.
StartDispatch(b) ==
  /\ up /\ core[b] = "none"
  /\ core' = [core EXCEPT ![b] = "dispatching"]
  /\ UNCHANGED <<runs, be, arch, stopReq, reg, regUp, msgs, sent, published, wsRefs, up, crashes>>

\* AdoptExisting: the content tag already holds a COMPLETE index -> success
\* without a build (still through the gate when VerifyGate).
AdoptExisting(b) ==
  /\ Adopt /\ up /\ regUp /\ core[b] = "none"
  /\ reg # NoIndex
  /\ (VerifyGate => reg = Complete)
  /\ core' = [core EXCEPT ![b] = "succeeded"]
  /\ Publish(b)
  /\ UNCHANGED <<runs, be, arch, stopReq, reg, regUp, msgs, sent, wsRefs, up, crashes>>

\* provider.Dispatch reaches the backend. Strict: the idempotency token
\* (BuildID) makes a retry return the same run (runs unchanged: the retry is
\* a stutter). OutcomeOnly: a retry or a backend quirk may start a second
\* run for the same BuildID. Only a "dispatching" request calls Dispatch: an
\* abandoned BuildID is never re-dispatched (design §3.4).
DispatchCall(b) ==
  /\ up /\ core[b] = "dispatching"
  /\ runs[b] < MaxDispatchCalls
  /\ runs' = [runs EXCEPT ![b] = IF Strict /\ @ >= 1 THEN @ ELSE @ + 1]
  /\ be' = [be EXCEPT ![b] = IF @ = "idle" THEN "running" ELSE @]
  /\ UNCHANGED <<core, arch, stopReq, reg, regUp, msgs, sent, published, wsRefs, up, crashes>>

\* The DB commit after a successful Dispatch.
Commit(b) ==
  /\ up /\ core[b] = "dispatching" /\ runs[b] >= 1
  /\ core' = [core EXCEPT ![b] = "dispatched"]
  /\ UNCHANGED <<runs, be, arch, stopReq, reg, regUp, msgs, sent, published, wsRefs, up, crashes>>

\* The save request gives up before (or instead of) the commit: Dispatch
\* returned an error (503 to the caller; Strict retries exhausted), or
\* Dispatch succeeded but the commit lost the coalescing race and the core
\* cancels the run it just started (cancel-on-conflict,
\* handlers/imagefactory_create.go:307-311). No row exists; the BuildID is
\* never reused; a started run is an orphan the backend ends by itself (or
\* by the conflict Cancel, when the provider returned a Ref).
Abandon(b) ==
  /\ up /\ core[b] = "dispatching"
  /\ core' = [core EXCEPT ![b] = "abandoned"]
  /\ \E stop \in BOOLEAN :
       /\ stop => runs[b] >= 1
       /\ stopReq' = [stopReq EXCEPT ![b] = stop]
  /\ UNCHANGED <<runs, be, arch, reg, regUp, msgs, sent, published, wsRefs, up, crashes>>

\* Apply an observed backend outcome (from a callback OR a poll).
\* Guarded: only a non-terminal row moves. Unguarded: today's
\* TransitionBuildSucceeded (no WHERE status=...) - any row moves.
Observe(b, o) ==
  LET movable == IF Guarded THEN core[b] = "dispatched"
                 ELSE core[b] \in {"dispatched", "verifying"} \cup Terminal
  IN
  /\ movable
  /\ CASE o = "succeeded" ->
            IF VerifyGate
            THEN /\ core' = [core EXCEPT ![b] = "verifying"]
                 /\ UNCHANGED published
            ELSE /\ core' = [core EXCEPT ![b] = "succeeded"]
                 /\ Publish(b)
       [] o = "failed"  -> /\ core' = [core EXCEPT ![b] = "failed"]
                           /\ UNCHANGED published
       [] o = "stopped" -> /\ core' = [core EXCEPT ![b] = "cancelled"]
                           /\ UNCHANGED published

\* Push path: the callback handler receives a (possibly duplicate, late,
\* reordered) message. Delivery does not consume it.
Deliver(b, o) ==
  /\ Push /\ up /\ [b |-> b, o |-> o] \in msgs
  /\ Observe(b, o)
  /\ UNCHANGED <<runs, be, arch, stopReq, reg, regUp, msgs, sent, wsRefs, up, crashes>>

\* Pull path: the reconciler reads the backend's authoritative state.
PollStatus(b) ==
  /\ Poll /\ up /\ be[b] \in BeTerminal
  /\ Observe(b, be[b])
  /\ UNCHANGED <<runs, be, arch, stopReq, reg, regUp, msgs, sent, wsRefs, up, crashes>>

\* The multi-arch gate: ResolveImage reads the index. Complete -> succeeded
\* + publish; incomplete or absent -> failed. Registry unavailable ->
\* not enabled (the row stays verifying; never "absent").
Verify(b) ==
  /\ up /\ regUp /\ core[b] = "verifying"
  /\ IF reg = Complete
     THEN /\ core' = [core EXCEPT ![b] = "succeeded"]
          /\ Publish(b)
     ELSE /\ core' = [core EXCEPT ![b] = "failed"]
          /\ UNCHANGED published
  /\ UNCHANGED <<runs, be, arch, stopReq, reg, regUp, msgs, sent, wsRefs, up, crashes>>

\* User/admin/conflict cancel: guarded transition first, then StopBuild.
Cancel(b) ==
  /\ up /\ core[b] \in InFlight
  /\ core' = [core EXCEPT ![b] = "cancelled"]
  /\ stopReq' = [stopReq EXCEPT ![b] = TRUE]
  /\ UNCHANGED <<runs, be, arch, reg, regUp, msgs, sent, published, wsRefs, up, crashes>>

\* Core deadline (reconciler): StopBuild + timed_out.
Timeout(b) ==
  /\ Deadline /\ up /\ core[b] \in InFlight
  /\ core' = [core EXCEPT ![b] = "timed_out"]
  /\ stopReq' = [stopReq EXCEPT ![b] = TRUE]
  /\ UNCHANGED <<runs, be, arch, reg, regUp, msgs, sent, published, wsRefs, up, crashes>>

\* A workspace launch resolves a config to a SUCCEEDED build's image_ref.
Launch(b) ==
  /\ up /\ core[b] = "succeeded" /\ b \notin wsRefs
  /\ wsRefs' = wsRefs \cup {b}
  /\ UNCHANGED <<core, runs, be, arch, stopReq, reg, regUp, msgs, sent, published, up, crashes>>

\* API restart. A Dispatch in flight before its commit is abandoned: no
\* row, the BuildID is never reused, the backend run (if any) is an orphan.
Crash ==
  /\ up /\ crashes < MaxCrashes
  /\ up' = FALSE
  /\ crashes' = crashes + 1
  /\ core' = [b \in Builds |-> IF core[b] = "dispatching" THEN "abandoned" ELSE core[b]]
  /\ UNCHANGED <<runs, be, arch, stopReq, reg, regUp, msgs, sent, published, wsRefs>>

Recover ==
  /\ ~up /\ up' = TRUE
  /\ UNCHANGED <<core, runs, be, arch, stopReq, reg, regUp, msgs, sent, published, wsRefs, crashes>>

(* ------------------------------ backend ------------------------------- *)

ArchPush(b, a) ==
  /\ be[b] = "running" /\ arch[b][a] = "pending"
  /\ arch' = [arch EXCEPT ![b][a] = "pushed"]
  /\ UNCHANGED <<core, runs, be, stopReq, reg, regUp, msgs, sent, published, wsRefs, up, crashes>>

ArchFail(b, a) ==
  /\ be[b] = "running" /\ arch[b][a] = "pending"
  /\ arch' = [arch EXCEPT ![b][a] = "failed"]
  /\ UNCHANGED <<core, runs, be, stopReq, reg, regUp, msgs, sent, published, wsRefs, up, crashes>>

\* Correct merge: only after EVERY arch pushed. The tag is immutable: an
\* existing complete index makes the merge a no-op success; an existing
\* INCOMPLETE index (from a faulty build) makes the push fail.
Merge(b) ==
  /\ be[b] = "running" /\ ~stopReq[b]
  /\ \A a \in Arches : arch[b][a] = "pushed"
  /\ IF reg = NoIndex \/ reg = Complete
     THEN /\ reg' = Complete
          /\ be' = [be EXCEPT ![b] = "succeeded"]
     ELSE /\ be' = [be EXCEPT ![b] = "failed"]
          /\ UNCHANGED reg
  /\ UNCHANGED <<core, runs, arch, stopReq, regUp, msgs, sent, published, wsRefs, up, crashes>>

\* A provider violating the contract: reports success having pushed an
\* index with only the arches that happened to finish (possibly none).
FaultyMerge(b) ==
  /\ FaultyProvider
  /\ be[b] = "running" /\ ~stopReq[b]
  /\ LET done == {a \in Arches : arch[b][a] = "pushed"} IN
     /\ done # Arches
     /\ reg' = IF reg = NoIndex /\ done # {} THEN Idx(done) ELSE reg
  /\ be' = [be EXCEPT ![b] = "succeeded"]
  /\ UNCHANGED <<core, runs, arch, stopReq, regUp, msgs, sent, published, wsRefs, up, crashes>>

\* fast-fail: one arch failed -> the build fails; merge never runs.
\* Also: the backend's own timeout / infra fault at any point.
BackendFail(b) ==
  /\ be[b] = "running"
  /\ be' = [be EXCEPT ![b] = "failed"]
  /\ UNCHANGED <<core, runs, arch, stopReq, reg, regUp, msgs, sent, published, wsRefs, up, crashes>>

BackendStop(b) ==
  /\ be[b] = "running" /\ stopReq[b]
  /\ be' = [be EXCEPT ![b] = "stopped"]
  /\ UNCHANGED <<core, runs, arch, stopReq, reg, regUp, msgs, sent, published, wsRefs, up, crashes>>

\* Push providers emit exactly one callback per terminal backend build.
SendCallback(b) ==
  /\ Push /\ be[b] \in BeTerminal /\ ~sent[b]
  /\ msgs' = msgs \cup {[b |-> b, o |-> be[b]]}
  /\ sent' = [sent EXCEPT ![b] = TRUE]
  /\ UNCHANGED <<core, runs, be, arch, stopReq, reg, regUp, published, wsRefs, up, crashes>>

LoseCallback(b, o) ==
  /\ [b |-> b, o |-> o] \in msgs
  /\ msgs' = msgs \ {[b |-> b, o |-> o]}
  /\ UNCHANGED <<core, runs, be, arch, stopReq, reg, sent, regUp, published, wsRefs, up, crashes>>

RegDown == /\ regUp /\ regUp' = FALSE
           /\ UNCHANGED <<core, runs, be, arch, stopReq, reg, msgs, sent, published, wsRefs, up, crashes>>
RegRecover == /\ ~regUp /\ regUp' = TRUE
           /\ UNCHANGED <<core, runs, be, arch, stopReq, reg, msgs, sent, published, wsRefs, up, crashes>>

Next ==
  \/ \E b \in Builds :
       \/ StartDispatch(b) \/ AdoptExisting(b) \/ DispatchCall(b) \/ Commit(b)
       \/ Abandon(b)
       \/ PollStatus(b) \/ Verify(b) \/ Cancel(b) \/ Timeout(b) \/ Launch(b)
       \/ Merge(b) \/ FaultyMerge(b) \/ BackendFail(b) \/ BackendStop(b)
       \/ SendCallback(b)
       \/ \E a \in Arches : ArchPush(b, a) \/ ArchFail(b, a)
       \/ \E o \in Outcome : Deliver(b, o) \/ LoseCallback(b, o)
  \/ Crash \/ Recover \/ RegDown \/ RegRecover

(* Real time and a non-adversarial world: the backend makes progress and
   its own timeouts fire; the API comes back; the reconciler ticks; the
   registry recovers; a deadline eventually passes. Callbacks may be lost
   (no fairness that forces delivery over loss). *)
Fairness ==
  /\ \A b \in Builds :
       /\ WF_vars(BackendFail(b)) /\ WF_vars(BackendStop(b))
       /\ WF_vars(Commit(b)) /\ WF_vars(DispatchCall(b))
       /\ SF_vars(PollStatus(b)) /\ SF_vars(Verify(b)) /\ SF_vars(Timeout(b))
  /\ WF_vars(Recover) /\ WF_vars(RegRecover)

Spec == Init /\ [][Next]_vars /\ Fairness

(* ------------------------------ safety -------------------------------- *)

\* No workspace ever references an image whose build did not succeed.
NoWorkspaceOnUnsucceeded == \A b \in wsRefs : core[b] = "succeeded"

\* Multi-arch, always: anything published or launched has an index holding
\* EVERY platform.
PublishedIsMultiArch == \A b \in Builds : published[b] > 0 => reg = Complete

\* The image ref is published at most once per successful build, and only
\* for a successful build.
PublishAtMostOnce == \A b \in Builds : published[b] <= 1
PublishOnlyOnSuccess == \A b \in Builds : published[b] > 0 => core[b] = "succeeded"

\* A cancelled or timed-out build never publishes (and neither does a failed one).
CancelledNeverPublishes ==
  \A b \in Builds : core[b] \in {"cancelled", "timed_out", "failed"} => published[b] = 0

\* Strict providers start one backend build per BuildID, however often
\* Dispatch is retried.
StrictOneRun == Strict => \A b \in Builds : runs[b] <= 1

\* Terminal states are absorbing (a transition property).
TerminalAbsorbing ==
  [][\A b \in Builds : core[b] \in Terminal => core'[b] = core[b]]_vars

(* ------------------------------ liveness ------------------------------ *)

\* Every committed build reaches a terminal state.
EveryBuildTerminates ==
  \A b \in Builds : (core[b] \in InFlight) ~> (core[b] \in Terminal)

\* Every backend run (including an orphan from an abandoned dispatch, and a
\* build the core cancelled) stops - nothing burns build-minutes forever.
BackendRunsEnd == \A b \in Builds : (be[b] = "running") ~> (be[b] \in BeTerminal)

StateConstraint == crashes <= MaxCrashes

\* Builds are interchangeable model values: safety-only configs may use symmetry.
BuildSymmetry == Permutations(Builds)
=============================================================================
