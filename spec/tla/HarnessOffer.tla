----------------------------- MODULE HarnessOffer -----------------------------
(***************************************************************************
 * A TLA+ model of the harness OFFER + BIND protocol across the API and the
 * controller (tsk-crimson-tanker-endures, owner directive 2026-12-28: "pi
 * harnesses supported by default").
 *
 * THE FAILURE IT RETIRES: "offered but unbuildable". pi was in the
 * instance's harness.enabled set while the controller ran the
 * single-container topology; the API offered pi, accepted the user's bind,
 * and the controller then refused the pod build
 * (controller/internal/workspace/harness_delivery.go
 * validateWorkspaceHarness: supervise-pi is a PID-1 supervisor that only
 * the agentd sidecar topology runs). The workspace was bound for life to a
 * harness the deployment could not build.
 *
 * THE PROTOCOL (fixed, #2660): the controller publishes its own build
 * verdicts (the llmsafespaces-controller-harnesses ConfigMap, computed by
 * the same harnessBuildError its pod build uses) and the API reads them.
 * The OFFER is
 * enabled ∩ deliverable; a bind (create, PUT /harness, first session) to
 * an undeliverable harness is refused AT THE API with the typed 422
 * workspace_harness_unbuildable, before any CRD write. The controller's own
 * refusal stays as the backstop and is never reached.
 *
 * Abstractions:
 *   - the deployment topology (sidecar on/off, pi overlay image present)
 *     is chosen at Init and fixed for the run: the API and the controller
 *     see the SAME verdicts (the controller publishes them at startup;
 *     the API's fail-open on an absent ConfigMap is out of scope here
 *     and is guarded by the pi e2e lane's P0). A topology change is a new
 *     deploy, i.e. a new run of this model.
 *   - users and API clients may ask for ANY harness, offered or not (the
 *     API is not the picker).
 *   - the operator may toggle pi (opencode is locked) at any time; the
 *     unset default is {opencode, pi} (adminTouched = FALSE).
 *
 * The constant ApiChecksDeliverability selects the code under check:
 * TRUE is the fix; FALSE is the pre-fix API (offer = enabled, bind
 * admits on enablement only). NEG_HarnessOfferNoDeliverability.cfg runs
 * FALSE and must keep FAILING NoOfferedButUnbuildable.
 ***************************************************************************)
EXTENDS Naturals, FiniteSets

CONSTANTS
    Workspaces,               \* model values, e.g. {w1, w2}
    ApiChecksDeliverability   \* TRUE = the fix; FALSE = the pre-fix API

Harnesses == {"opencode", "pi"}
Locked    == {"opencode"}
Default   == {"opencode", "pi"}  \* pkg/settings registry default (was {"opencode"})

States == {"absent", "accepted", "refusedApi", "running", "refusedController"}

VARIABLES
    sidecar,       \* controller runs the agentd sidecar topology
    piImage,       \* controller has the pi overlay image configured
    enabled,       \* the harness.enabled setting (as read: Locked always in)
    adminTouched,  \* the operator has written harness.enabled
    harness,       \* ws -> requested/bound harness ("none" before a request)
    state          \* ws -> lifecycle state

vars == <<sidecar, piImage, enabled, adminTouched, harness, state>>

\* The controller's pod-build rule (validateWorkspaceHarness).
Deliverable(h) ==
    \/ h = "opencode"
    \/ (h = "pi" /\ piImage /\ sidecar)

\* What the API offers new binds (EnabledHarnesses / HarnessCatalog.enabled).
Offer ==
    IF ApiChecksDeliverability
    THEN {h \in enabled : Deliverable(h)}
    ELSE enabled

\* The API's bind admission (validateHarnessForBind).
ApiAdmits(h) ==
    IF ApiChecksDeliverability
    THEN h \in enabled /\ Deliverable(h)
    ELSE h \in enabled

TypeOK ==
    /\ sidecar \in BOOLEAN
    /\ piImage \in BOOLEAN
    /\ enabled \subseteq Harnesses
    /\ Locked \subseteq enabled
    /\ adminTouched \in BOOLEAN
    /\ harness \in [Workspaces -> Harnesses \cup {"none"}]
    /\ state \in [Workspaces -> States]

Init ==
    /\ sidecar \in BOOLEAN
    /\ piImage \in BOOLEAN
    /\ enabled = Default
    /\ adminTouched = FALSE
    /\ harness = [w \in Workspaces |-> "none"]
    /\ state = [w \in Workspaces |-> "absent"]

\* The operator writes the enabled set (opencode is unioned back in).
AdminSet(s) ==
    /\ enabled' = s \cup Locked
    /\ adminTouched' = TRUE
    /\ UNCHANGED <<sidecar, piImage, harness, state>>

\* A create/bind request for ANY harness reaches the API, which admits or
\* refuses it before any CRD write.
Request(w, h) ==
    /\ state[w] = "absent"
    /\ harness' = [harness EXCEPT ![w] = h]
    /\ state' = [state EXCEPT ![w] = IF ApiAdmits(h) THEN "accepted" ELSE "refusedApi"]
    /\ UNCHANGED <<sidecar, piImage, enabled, adminTouched>>

\* The controller reconciles an accepted (bound) workspace.
Build(w) ==
    /\ state[w] = "accepted"
    /\ state' = [state EXCEPT ![w] = IF Deliverable(harness[w]) THEN "running" ELSE "refusedController"]
    /\ UNCHANGED <<sidecar, piImage, enabled, adminTouched, harness>>

Next ==
    \/ \E s \in SUBSET Harnesses : AdminSet(s)
    \/ \E w \in Workspaces, h \in Harnesses : Request(w, h)
    \/ \E w \in Workspaces : Build(w)

Spec == Init /\ [][Next]_vars /\ \A w \in Workspaces : WF_vars(Build(w))

\* The state space is finite already; the constraint is the lane's
\* mandatory bound (every MC_*.cfg carries one) and prunes nothing.
StateConstraint == Cardinality(enabled) <= Cardinality(Harnesses)

-----------------------------------------------------------------------------
(* Safety *)

\* THE invariant: no workspace is ever accepted and then refused by the
\* controller — the API never binds what the controller cannot build.
NoOfferedButUnbuildable == \A w \in Workspaces : state[w] # "refusedController"

\* The offer never contains an undeliverable harness.
OfferDeliverable == \A h \in Offer : Deliverable(h)

\* An enabled harness withheld from the offer is exactly an undeliverable
\* one (the catalog lists it with its reason — never a silent omission).
WithheldIsUndeliverable == \A h \in enabled \ Offer : ~Deliverable(h)

\* The default offers pi wherever the deployment can deliver it — no
\* operator action needed (the owner directive).
DefaultOffersDeliverablePi ==
    (~adminTouched /\ Deliverable("pi")) => "pi" \in Offer

\* opencode is always enabled.
OpencodeLocked == "opencode" \in enabled

-----------------------------------------------------------------------------
(* Liveness *)

\* Every accepted workspace gets built and runs.
AcceptedRuns == \A w \in Workspaces : (state[w] = "accepted") ~> (state[w] = "running")

=============================================================================
