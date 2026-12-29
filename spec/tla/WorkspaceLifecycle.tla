-------------------------- MODULE WorkspaceLifecycle --------------------------
(***************************************************************************
 * A TLA+ model of the controller's WORKSPACE PHASE MACHINE: one Workspace
 * CR, its one deterministically-named pod (podName(ws.Name, uid)), its PVC,
 * and the spec-side requests the API writes (spec.suspend,
 * spec.restartGeneration, the deletionTimestamp) — reconciled by
 * controller/internal/workspace (reconciler.go dispatch, phase_pending.go,
 * phase_creating.go, phase_active.go, phase_suspend.go,
 * phase_terminating.go, recovery_policy.go's enterRecovery/clearRecovery).
 * Coverage audit S8 / gap 7 (test-audit/01-matrix.md §7.2 M3).
 *
 * ONE RECONCILE = ONE ATOMIC STEP. A handler reads the CR, its pod and
 * PVC, then writes status once; a failed write (409, transport) is a
 * stutter — the handler returns err and the next reconcile re-reads. The
 * model therefore checks the handlers' DECISIONS, not the apiserver's
 * write protocol (SprintBoard/FailureAccounting cover the CAS classes;
 * finding L5's consume/clear window is PR #2588's).
 *
 * THE ENVIRONMENT
 *   kubelet   PodSettle (a starting pod becomes running, crash-looping,
 *             Failed, or stuck — ImagePullBackOff / Unschedulable /
 *             FailedMount; WEAKLY FAIR: the 5-/10-minute Pending timeouts
 *             in handleCreating guarantee a verdict), PodCrash (a running
 *             container crashes: crashloop (incl. OOMKilled under
 *             RestartPolicy Always) or pod Failed (eviction); UNFAIR),
 *             PodRecover (a crash loop heals itself; UNFAIR), PodReap (a
 *             deleted pod finishes terminating; WEAKLY FAIR).
 *   apiserver admission ∈ {admit, refuse}: a namespace LimitRange /
 *             ResourceQuota / policy webhook. AdmissionFlip is UNFAIR —
 *             a refusal may persist forever (an operator must act).
 *   user/API  UserSuspend (spec.suspend=&true, only in Pending/Creating/
 *             Active and only when no request is outstanding — the API's
 *             own phase gate), UserResume (&false, only in Suspended),
 *             UserRestart (restartGeneration++ — Refresh/Restart compute,
 *             bounded by MaxGen), UserDelete (deletionTimestamp). All
 *             UNFAIR.
 *   The controller's own clock-driven decisions (idle/timeout suspend in
 *   Active, the suspended-TTL expiry) are UNFAIR controller actions.
 *
 * ABSTRACTIONS (documented, not shortcuts)
 *   - Failure classes collapse into ONE saturating counter: the code's
 *     counters are class-agnostic (recovery_policy.go markRecoveryExhausted)
 *     and every decision tests only `failures >= ExhaustionAfter`, so
 *     0..ExhaustionAfter is an exact quotient. Backoff (NextRetryAt) only
 *     delays the next Create; time is abstracted away.
 *   - The #761 busy-session drain before an Active recycle is bounded
 *     (drainStallBound) and only delays; it is elided.
 *   - PVC creation+binding is one step (WaitForFirstConsumer and the
 *     Pending-timeout recovery are not modelled).
 *   - pod = "refused" is the apiserver's verdict on the LAST Create: no
 *     pod object exists (Get is NotFound), exactly like "none".
 *   - seen is the "no unobserved event" ghost: every environment step
 *     clears it, every reconcile sets it. It is the bounded grace in
 *     ActiveImpliesRunningPod — between a pod crash and the next
 *     reconcile the CR may still say Active.
 *
 * DEFENSES (constants; MC_ sets them all TRUE, each NEG_ drops ONE)
 *   MarkExhaustion      enterRecovery flags RecoveryExhausted on the
 *                       threshold crossing (#760).
 *   SurfaceRefusal      an admission refusal writes PodCreateFailed with
 *                       the apiserver's words (#2568).
 *   SuspendKeepsPVC     handleSuspending deletes the pod, never the PVC.
 *   RebuildOnBump       a restartGeneration bump observed in Creating
 *                       deletes the existing pod for a rebuild (#935 Gap 3).
 *   RecoverCrashloop    handleCreating's FN3d: a main-container crash loop
 *                       beyond the timeout is deleted and enters recovery.
 *                       Found BY THIS MODEL: before it, Active's crashloop
 *                       branch funneled the pod to Creating without
 *                       deleting it (as does a first-boot crash) and no
 *                       Creating branch matched a Running-but-never-Ready
 *                       pod — a silent eternal Creating.
 *   ProvisionBeforeBuild finding L7, also found BY THIS MODEL: a workspace
 *                       suspended in Pending before handlePending created
 *                       its PVC resumed straight into Creating, whose
 *                       buildPod mounted claimName "" — refused by the
 *                       apiserver on every attempt (surfaced, so
 *                       CreateResolves held, but it never healed). The fix
 *                       is two layers: handleResuming converges the PVC
 *                       (ensurePVC, the create path's step) before Creating,
 *                       and buildPod refuses an empty claim
 *                       (errPVCNameUnset → VolumeNotProvisioned, back to
 *                       Pending). With the resume layer on, the build guard
 *                       is unreachable here — Creating is only ever entered
 *                       with a PVC — so it is defense in depth (a status that
 *                       lost its PVC name, not modelled).
 ***************************************************************************)
EXTENDS Naturals

CONSTANTS
    MaxGen,            \* bound on spec.restartGeneration
    ExhaustionAfter,   \* recoveryPolicies[*].ExhaustionAfter (quotiented)
    MarkExhaustion, SurfaceRefusal, SuspendKeepsPVC, RebuildOnBump, RecoverCrashloop,
    ProvisionBeforeBuild

ASSUME MaxGen \in Nat /\ ExhaustionAfter \in Nat \ {0}
ASSUME \A b \in {MarkExhaustion, SurfaceRefusal, SuspendKeepsPVC, RebuildOnBump, RecoverCrashloop,
                 ProvisionBeforeBuild} :
         b \in BOOLEAN

Phases    == {"Pending", "Creating", "Active", "Suspending", "Suspended",
              "Resuming", "Terminating", "Gone"}
PodStates == {"none", "refused", "starting", "running", "crashloop",
              "failed", "stuck", "terminating"}
NoObject  == {"none", "refused"}            \* Get(pod) is NotFound
Live      == PodStates \ (NoObject \cup {"terminating"})

VARIABLES
    phase,        \* Status.Phase
    pod,          \* the deterministic-name pod (or the last Create verdict)
    podGen,       \* restartGeneration the pod was built from
    pvc,          \* "none" | "bound"
    dataLost,     \* ghost: a PVC was deleted outside termination
    specGen,      \* Spec.RestartGeneration
    obsGen,       \* Status.ObservedRestartGeneration
    admission,    \* "admit" | "refuse"
    refusedCond,  \* PodCreateFailed=True
    failures,     \* Status.ConsecutiveFailures, saturated at ExhaustionAfter
    exhausted,    \* RecoveryExhausted condition present
    suspendReq,   \* Spec.Suspend: "nil" | "true" | "false"
    deleteReq,    \* deletionTimestamp set
    seen          \* ghost: the controller has observed the latest event

vars == <<phase, pod, podGen, pvc, dataLost, specGen, obsGen, admission,
          refusedCond, failures, exhausted, suspendReq, deleteReq, seen>>

TypeOK ==
    /\ phase \in Phases
    /\ pod \in PodStates
    /\ podGen \in 0..MaxGen
    /\ pvc \in {"none", "bound"}
    /\ dataLost \in BOOLEAN
    /\ specGen \in 0..MaxGen /\ obsGen \in 0..MaxGen /\ obsGen <= specGen
    /\ admission \in {"admit", "refuse"}
    /\ refusedCond \in BOOLEAN
    /\ failures \in 0..ExhaustionAfter
    /\ exhausted \in BOOLEAN
    /\ suspendReq \in {"nil", "true", "false"}
    /\ deleteReq \in BOOLEAN
    /\ seen \in BOOLEAN

Init ==
    /\ phase = "Pending"
    /\ pod = "none" /\ podGen = 0
    /\ pvc = "none" /\ dataLost = FALSE
    /\ specGen = 0 /\ obsGen = 0
    /\ admission \in {"admit", "refuse"}
    /\ refusedCond = FALSE
    /\ failures = 0 /\ exhausted = FALSE
    /\ suspendReq = "nil" /\ deleteReq = FALSE
    /\ seen = TRUE

Min(a, b) == IF a < b THEN a ELSE b

\* deletePodByName: a live pod starts terminating; "no object" stays so
\* (a refused verdict is spent — the next Create is a fresh attempt).
Deleted(p) == IF p \in Live THEN "terminating"
              ELSE IF p = "refused" THEN "none" ELSE p

\* recovery_policy.go enterRecovery: count, flag on the crossing, Creating.
Recover ==
    /\ failures' = Min(failures + 1, ExhaustionAfter)
    /\ exhausted' = (exhausted \/ (MarkExhaustion /\ failures + 1 >= ExhaustionAfter))
    /\ phase' = "Creating"

\* clearRecoveryState (+ the RecoveryExhausted condition, #760).
ClearRecovery == failures' = 0 /\ exhausted' = FALSE

----------------------------------------------------------------------------
(* The controller: one reconcile of the current phase. *)

\* handleDeletion → handleTerminating, and the TTL path's Terminating.
RTerminate ==
    /\ deleteReq \/ phase = "Terminating"
    /\ phase # "Gone"
    /\ phase' = "Gone"
    /\ pod' = Deleted(pod)
    /\ pvc' = "none"                       \* intended: termination owns the volume
    /\ UNCHANGED <<podGen, dataLost, specGen, obsGen, admission, refusedCond,
                   failures, exhausted, suspendReq, deleteReq>>

\* suspendFromPreActive: Pending/Creating honour spec.suspend=&true directly.
RSuspendPreActive ==
    /\ ~deleteReq /\ phase \in {"Pending", "Creating"} /\ suspendReq = "true"
    /\ phase' = "Suspended"
    /\ pod' = Deleted(pod)
    /\ ClearRecovery
    /\ suspendReq' = "nil"
    /\ UNCHANGED <<podGen, pvc, dataLost, specGen, obsGen, admission,
                   refusedCond, deleteReq>>

\* handlePending: ensure the PVC, then Creating.
RPending ==
    /\ ~deleteReq /\ phase = "Pending" /\ suspendReq # "true"
    /\ IF pvc = "none"
         THEN pvc' = "bound" /\ phase' = "Pending"
         ELSE pvc' = pvc /\ phase' = "Creating"
    /\ UNCHANGED <<pod, podGen, dataLost, specGen, obsGen, admission,
                   refusedCond, failures, exhausted, suspendReq, deleteReq>>

\* handleCreating, branch by branch in the code's order.
RCreating ==
    /\ ~deleteReq /\ phase = "Creating" /\ suspendReq # "true"
    /\ UNCHANGED <<pvc, dataLost, specGen, admission, suspendReq, deleteReq>>
    /\ LET bumped == specGen > obsGen IN
       CASE pod \in NoObject /\ pvc = "none" /\ ProvisionBeforeBuild ->
              \* L7 build guard: buildPod's errPVCNameUnset —
              \* VolumeNotProvisioned, back to Pending (ensurePVC). No Create.
              /\ phase' = "Pending"
              /\ UNCHANGED <<pod, podGen, obsGen, refusedCond, failures, exhausted>>
         [] pod \in NoObject ->
              \* Create (after the bump bookkeeping in the same pass).
              /\ obsGen' = specGen
              /\ IF bumped THEN ClearRecovery ELSE UNCHANGED <<failures, exhausted>>
              /\ phase' = "Creating"
              /\ IF admission = "admit" /\ pvc = "bound"
                   THEN /\ pod' = "starting" /\ podGen' = specGen
                        /\ refusedCond' = FALSE       \* clearPodCreateFailed
                   ELSE \* refused (LimitRange/quota/webhook, or no claim to mount)
                        /\ pod' = "refused" /\ podGen' = podGen
                        /\ refusedCond' = (refusedCond \/ SurfaceRefusal)
         [] pod = "terminating" ->
              \* wait for the reap; the in-memory bump bookkeeping is not
              \* persisted on this early return.
              UNCHANGED <<phase, pod, podGen, obsGen, refusedCond, failures, exhausted>>
         [] bumped ->
              \* #935 Gap 3: delete the existing pod and rebuild from spec.
              /\ obsGen' = specGen
              /\ ClearRecovery
              /\ pod' = IF RebuildOnBump THEN Deleted(pod) ELSE pod
              /\ UNCHANGED <<phase, podGen, refusedCond>>
         [] pod = "running" ->
              /\ phase' = "Active"
              /\ UNCHANGED <<pod, podGen, obsGen, refusedCond, failures, exhausted>>
         [] pod \in {"failed", "stuck"} ->
              \* F49 PodFailed; FN3a/FN3b Pending timeouts: delete, recover.
              /\ pod' = Deleted(pod) /\ Recover
              /\ UNCHANGED <<podGen, obsGen, refusedCond>>
         [] pod = "crashloop" /\ RecoverCrashloop ->
              \* FN3d: main-container crash loop beyond the timeout.
              /\ pod' = Deleted(pod) /\ Recover
              /\ UNCHANGED <<podGen, obsGen, refusedCond>>
         [] OTHER ->
              \* starting (wait for the kubelet), or — without FN3d — a
              \* crash loop: the 2s fall-through requeue.
              UNCHANGED <<phase, pod, podGen, obsGen, refusedCond, failures, exhausted>>

\* handleActive, branch by branch in the code's order.
RActive ==
    /\ ~deleteReq /\ phase = "Active"
    /\ UNCHANGED <<pvc, dataLost, specGen, admission, refusedCond, deleteReq>>
    /\ CASE suspendReq = "true" ->
              \* transitionActiveToSuspending, then clearSuspendRequest.
              /\ phase' = "Suspending" /\ suspendReq' = "nil"
              /\ UNCHANGED <<pod, podGen, obsGen, failures, exhausted>>
         [] specGen > obsGen ->
              \* restart generation: delete the pod, back to Creating.
              /\ phase' = "Creating" /\ pod' = Deleted(pod) /\ obsGen' = specGen
              /\ UNCHANGED <<podGen, failures, exhausted, suspendReq>>
         [] pod \in NoObject \cup {"failed", "stuck", "starting", "crashloop"} ->
              \* pod gone (Infrastructure), not Running, or CrashLoopBackOff:
              \* enterRecovery — which does NOT delete the pod.
              /\ Recover
              /\ UNCHANGED <<pod, podGen, obsGen, suspendReq>>
         [] pod = "terminating" ->
              /\ phase' = "Creating"
              /\ UNCHANGED <<pod, podGen, obsGen, failures, exhausted, suspendReq>>
         [] OTHER ->
              \* running and healthy: maybeResetConsecutiveFailures may
              \* (after the stability window) clear the recovery state.
              /\ \/ ClearRecovery
                 \/ UNCHANGED <<failures, exhausted>>
              /\ UNCHANGED <<phase, pod, podGen, obsGen, suspendReq>>

\* handleSuspending: delete the pod (never the PVC), Suspended.
RSuspending ==
    /\ ~deleteReq /\ phase = "Suspending"
    /\ phase' = "Suspended"
    /\ pod' = Deleted(pod)
    /\ ClearRecovery
    /\ IF SuspendKeepsPVC
         THEN UNCHANGED <<pvc, dataLost>>
         ELSE pvc' = "none" /\ dataLost' = (dataLost \/ pvc = "bound")
    /\ UNCHANGED <<podGen, specGen, obsGen, admission, refusedCond, suspendReq, deleteReq>>

\* handleSuspended: an explicit &false resumes (and is cleared).
RSuspended ==
    /\ ~deleteReq /\ phase = "Suspended" /\ suspendReq = "false"
    /\ phase' = "Resuming" /\ suspendReq' = "nil"
    /\ UNCHANGED <<pod, podGen, pvc, dataLost, specGen, obsGen, admission,
                   refusedCond, failures, exhausted, deleteReq>>

\* handleResuming: converge the PVC (L7 fix: ensurePVC when Status.PVCName
\* is empty — the phase stays Resuming until it exists), then Creating.
\* Without the fix it goes straight to Creating with whatever PVC exists.
RResuming ==
    /\ ~deleteReq /\ phase = "Resuming"
    /\ IF ProvisionBeforeBuild /\ pvc = "none"
         THEN pvc' = "bound" /\ phase' = "Resuming"
         ELSE pvc' = pvc /\ phase' = "Creating"
    /\ UNCHANGED <<pod, podGen, dataLost, specGen, obsGen, admission,
                   refusedCond, failures, exhausted, suspendReq, deleteReq>>

ReconcileStep ==
    \/ RTerminate \/ RSuspendPreActive \/ RPending \/ RCreating
    \/ RActive \/ RSuspending \/ RSuspended \/ RResuming

Reconcile == ReconcileStep /\ seen' = TRUE

\* Clock-driven controller decisions (unfair: they need time to pass).
IdleSuspend ==       \* idle auto-suspend / spec.timeout in handleActive's tail
    /\ ~deleteReq /\ phase = "Active" /\ suspendReq # "true"
    /\ specGen = obsGen /\ pod = "running"
    /\ phase' = "Suspending" /\ seen' = TRUE
    /\ UNCHANGED <<pod, podGen, pvc, dataLost, specGen, obsGen, admission,
                   refusedCond, failures, exhausted, suspendReq, deleteReq>>

TTLExpire ==         \* handleSuspended: TTLSecondsAfterSuspended elapsed
    /\ ~deleteReq /\ phase = "Suspended" /\ suspendReq # "false"
    /\ phase' = "Terminating" /\ seen' = TRUE
    /\ UNCHANGED <<pod, podGen, pvc, dataLost, specGen, obsGen, admission,
                   refusedCond, failures, exhausted, suspendReq, deleteReq>>

----------------------------------------------------------------------------
(* The environment. Every step leaves an unobserved event (seen' = FALSE). *)

EnvPod(p) ==
    /\ pod' = p /\ seen' = FALSE
    /\ UNCHANGED <<phase, podGen, pvc, dataLost, specGen, obsGen, admission,
                   refusedCond, failures, exhausted, suspendReq, deleteReq>>

PodSettle  == pod = "starting" /\
              \E p \in IF pvc = "bound" THEN {"running", "crashloop", "failed", "stuck"}
                                         ELSE {"stuck"} : EnvPod(p)
PodCrash   == pod = "running" /\ \E p \in {"crashloop", "failed"} : EnvPod(p)
PodRecover == pod = "crashloop" /\ EnvPod("running")
PodReap    == pod = "terminating" /\ EnvPod("none")

AdmissionFlip ==
    /\ admission' = IF admission = "admit" THEN "refuse" ELSE "admit"
    /\ seen' = FALSE
    /\ UNCHANGED <<phase, pod, podGen, pvc, dataLost, specGen, obsGen,
                   refusedCond, failures, exhausted, suspendReq, deleteReq>>

UserSuspend ==
    /\ ~deleteReq /\ phase \in {"Pending", "Creating", "Active"} /\ suspendReq = "nil"
    /\ suspendReq' = "true" /\ seen' = FALSE
    /\ UNCHANGED <<phase, pod, podGen, pvc, dataLost, specGen, obsGen, admission,
                   refusedCond, failures, exhausted, deleteReq>>

UserResume ==
    /\ ~deleteReq /\ phase = "Suspended" /\ suspendReq = "nil"
    /\ suspendReq' = "false" /\ seen' = FALSE
    /\ UNCHANGED <<phase, pod, podGen, pvc, dataLost, specGen, obsGen, admission,
                   refusedCond, failures, exhausted, deleteReq>>

UserRestart ==
    /\ ~deleteReq /\ phase \notin {"Terminating", "Gone"} /\ specGen < MaxGen
    /\ specGen' = specGen + 1 /\ seen' = FALSE
    /\ UNCHANGED <<phase, pod, podGen, pvc, dataLost, obsGen, admission,
                   refusedCond, failures, exhausted, suspendReq, deleteReq>>

UserDelete ==
    /\ ~deleteReq /\ phase # "Gone"
    /\ deleteReq' = TRUE /\ seen' = FALSE
    /\ UNCHANGED <<phase, pod, podGen, pvc, dataLost, specGen, obsGen, admission,
                   refusedCond, failures, exhausted, suspendReq>>

Env ==
    \/ PodSettle \/ PodCrash \/ PodRecover \/ PodReap
    \/ AdmissionFlip \/ UserSuspend \/ UserResume \/ UserRestart \/ UserDelete

Next == Reconcile \/ IdleSuspend \/ TTLExpire \/ Env

Fairness ==
    /\ WF_vars(Reconcile)
    /\ WF_vars(PodSettle)
    /\ WF_vars(PodReap)

Spec == Init /\ [][Next]_vars /\ Fairness

\* Everything is finite already (MaxGen, the saturated counter); the lane
\* requires a CONSTRAINT on every MC_ config, and this one prunes nothing.
StateConstraint == specGen <= MaxGen

----------------------------------------------------------------------------
(* SAFETY *)

\* A new pod object appears only where no object of the deterministic name
\* exists (never beside a terminating predecessor).
AtMostOnePod ==
    [][(pod' = "starting" /\ pod # "starting") => (pod \in NoObject)]_vars

\* Once the controller has observed the latest event, an Active workspace
\* runs a Running pod built from the generation it claims to have observed.
ActiveImpliesRunningPod ==
    (phase = "Active" /\ seen) => (pod = "running" /\ podGen = obsGen)

\* L7: a pod Create is only ever attempted with a PVC to mount — never a
\* pod with claimName "" (the apiserver refuses it on every attempt).
NoClaimlessBuild ==
    [][(pod' # pod /\ pod' \in {"starting", "refused"}) => (pvc = "bound")]_vars

\* Suspension never destroys the workspace's volume.
SuspendPreservesPVC ==
    (phase \in {"Suspending", "Suspended", "Resuming"}) => ~dataLost

\* Terminating is one-way: nothing leaves Terminating except to Gone.
TerminatingAbsorbing ==
    [][(phase \in {"Terminating", "Gone"}) => (phase' \in {"Terminating", "Gone"})]_vars

\* A recovery loop at the threshold is flagged (retries continue, #760).
RecoveryBounded == failures < ExhaustionAfter \/ exhausted

\* An apiserver refusal is on the CR in the same reconcile that met it.
RefusalSurfaced == pod = "refused" => refusedCond

\* A resumed (or any) Active workspace runs on the volume it was created with.
ResumeRestoresState == phase = "Active" => (pvc = "bound" /\ ~dataLost)

----------------------------------------------------------------------------
(* LIVENESS (under WF on the reconcile, the kubelet's verdict and reap) *)

\* Never a silent eternal Creating: it reaches Active, the user's suspend
\* or delete, or a surfaced condition (PodCreateFailed / RecoveryExhausted).
CreateResolves ==
    (phase = "Creating") ~>
        (phase \in {"Active", "Suspended", "Gone"} \/ refusedCond \/ exhausted)

SuspendResolves == (suspendReq = "true") ~> (phase \in {"Suspended", "Gone"})

DeleteResolves == deleteReq ~> (phase = "Gone")

\* A resume request is honoured: the workspace leaves Suspended for Creating.
ResumeResolves == (suspendReq = "false") ~> (phase \in {"Creating", "Gone"})

\* L7: a resume SUCCEEDS — it reaches Active, the user's suspend or delete,
\* RecoveryExhausted, or a refusal the namespace's admission actually made
\* (an operator must act). A surfaced refusal while admission admits — the
\* claimName "" pod — is not success: CreateResolves accepts it, this does
\* not.
ResumeSucceeds ==
    (phase = "Resuming") ~>
        (phase \in {"Active", "Suspended", "Gone"} \/ exhausted
         \/ (refusedCond /\ admission = "refuse"))

=============================================================================
