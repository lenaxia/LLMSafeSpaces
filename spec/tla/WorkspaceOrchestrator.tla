------------------------- MODULE WorkspaceOrchestrator -------------------------
(***************************************************************************
 * The workspace orchestrator pointer (tsk-junior-henna-wounds; design of
 * record /workspace/orchestrator-lifecycle/01-design.md, corrected
 * 2026-12-30: roles are per-workspace, so the pointer is the ONLY
 * per-session notion of "the orchestrator").
 *
 * THE PROTOCOL. The workspace row carries ONE pointer column
 * (workspaces.orchestrator_session_id). "At most one orchestrator" is
 * structural: a column holds one value. The pointer is
 *   - None     a legacy workspace before the backfill pass,
 *   - Pending  being provisioned (a new workspace, a backfill with no
 *              eligible session, or a heal after a definitive loss),
 *   - s        a session id.
 * Every move is a compare-and-set. The guards under check:
 *   DeleteGuard     delete/archive of the pointer session needs a
 *                   successor (CAS first) or replace=fresh;
 *   FreshOrdered    replace=fresh runs create -> CAS -> delete, never
 *                   delete first;
 *   CleanupGuard    every automatic cleanup (janitor, ghost reap, archive
 *                   sweep, limit pruning) skips the pointer session;
 *   EligibleGuard   only a live, top-level, non-board/routine/child,
 *                   unarchived session may be designated;
 *   HealOnlyGone    the pointer is healed only on a DEFINITIVE harness
 *                   not-found, never on an indeterminate probe;
 *   ProvisionFair   a pending pointer is retried until provisioned.
 * MC_WorkspaceOrchestrator.cfg turns them all on; each NEG_*.cfg turns ONE
 * off and must keep failing its pinned property (negatives.tsv).
 *
 * Abstractions: one workspace (workspace deletion takes the orchestrator
 * with it and needs no guard); session kinds are fixed per id; ids are
 * never reused; the platform provisions only from ProvIds, users create
 * from UserIds; the environment's faults and the users' moves are bounded
 * by MaxEnv so liveness is checked under finitely many disturbances.
 ***************************************************************************)
EXTENDS Naturals, FiniteSets

CONSTANTS
    UserIds,        \* sessions a user (or the board/routines) creates
    ProvIds,        \* sessions the platform provisions as orchestrator
    BoardIds,       \* the subset of UserIds that are board/routine/child-owned
    MaxEnv,         \* bound on user moves + environment faults
    DeleteGuard, FreshOrdered, CleanupGuard, EligibleGuard,
    HealOnlyGone, ProvisionFair

Sessions == UserIds \cup ProvIds
None    == "none"
Pending == "pending"
NoS     == "nos"

Kind(s) == IF s \in BoardIds THEN "board" ELSE "plain"

VARIABLES
    status,      \* s -> "none" (never created) | "live" | "gone" (deleted / tombstoned)
    archived,    \* s -> BOOLEAN
    harnessHas,  \* s -> BOOLEAN: the harness still holds the session
    probe,       \* the identity plane's verdict on the CURRENT pointer: "unknown" | "present" | "gone"
    ptr,         \* None | Pending | a session
    freshNext,   \* NoS, or the provisioned id a delete-first replace=fresh still owes (NEG only)
    env          \* user moves + environment faults spent

vars == <<status, archived, harnessHas, probe, ptr, freshNext, env>>

Live(s) == status[s] = "live"
Eligible(s) == Live(s) /\ Kind(s) = "plain" /\ ~archived[s]
Admits(s) == IF EligibleGuard THEN Eligible(s) ELSE Live(s)
EnvOK == env < MaxEnv

TypeOK ==
    /\ status \in [Sessions -> {"none", "live", "gone"}]
    /\ archived \in [Sessions -> BOOLEAN]
    /\ harnessHas \in [Sessions -> BOOLEAN]
    /\ probe \in {"unknown", "present", "gone"}
    /\ ptr \in Sessions \cup {None, Pending}
    /\ freshNext \in ProvIds \cup {NoS}
    /\ env \in 0..MaxEnv

(* A new workspace starts Pending; a legacy (pre-release) workspace starts
   unset with any mix of pre-existing user sessions. *)
Init ==
    /\ \/ /\ ptr = Pending
          /\ status = [s \in Sessions |-> "none"]
       \/ /\ ptr = None
          /\ status \in [Sessions -> {"none", "live"}]
          /\ \A s \in ProvIds : status[s] = "none"
    /\ archived = [s \in Sessions |-> FALSE]
    /\ harnessHas = [s \in Sessions |-> status[s] = "live"]
    /\ probe = "unknown"
    /\ freshNext = NoS
    /\ env = 0

SetPtr(v) == /\ ptr' = v
             /\ probe' = IF v = ptr THEN probe ELSE "unknown"

(* ---------------- the platform ---------------- *)

\* Backfill: designate the most recently active eligible session (the
\* model picks any eligible one: recency is not a safety property).
BackfillDesignate(s) ==
    /\ ptr = None /\ Admits(s)
    /\ SetPtr(s)
    /\ UNCHANGED <<status, archived, harnessHas, freshNext, env>>

BackfillProvision ==
    /\ ptr = None /\ ~\E s \in Sessions : Eligible(s)
    /\ SetPtr(Pending)
    /\ UNCHANGED <<status, archived, harnessHas, freshNext, env>>

\* Provision: create a fresh session, then CAS Pending -> it.
Provision(n) ==
    /\ ptr = Pending /\ status[n] = "none"
    /\ status' = [status EXCEPT ![n] = "live"]
    /\ harnessHas' = [harnessHas EXCEPT ![n] = TRUE]
    /\ SetPtr(n)
    /\ UNCHANGED <<archived, freshNext, env>>

ProvisionAny == \E n \in ProvIds : Provision(n)

\* The identity plane's definitive by-key probe of the pointer session.
ProbeDefinitive ==
    /\ ptr \in Sessions
    /\ probe' = IF harnessHas[ptr] THEN "present" ELSE "gone"
    /\ UNCHANGED <<status, archived, harnessHas, ptr, freshNext, env>>

\* Heal a dangling pointer: back to Pending, so Provision replaces it.
Heal ==
    /\ ptr \in Sessions
    /\ IF HealOnlyGone THEN probe = "gone" ELSE probe \in {"gone", "unknown"}
    /\ SetPtr(Pending)
    /\ UNCHANGED <<status, archived, harnessHas, freshNext, env>>

\* Every automatic cleanup path (session janitor, ghost reap, archive
\* sweep, limit-driven pruning), abstracted to "may delete any session".
Cleanup(s) ==
    /\ Live(s)
    /\ CleanupGuard => s # ptr
    /\ status' = [status EXCEPT ![s] = "gone"]
    /\ UNCHANGED <<archived, harnessHas, probe, ptr, freshNext, env>>

\* The board aborts and archives its worker/reviewer sessions at story end.
BoardReap(s) ==
    /\ Live(s) /\ Kind(s) = "board"
    /\ status' = [status EXCEPT ![s] = "gone"]
    /\ UNCHANGED <<archived, harnessHas, probe, ptr, freshNext, env>>

\* The second half of a delete-first replace=fresh (NEG only).
FreshFinish ==
    /\ freshNext # NoS
    /\ status' = [status EXCEPT ![freshNext] = "live"]
    /\ harnessHas' = [harnessHas EXCEPT ![freshNext] = TRUE]
    /\ SetPtr(freshNext)
    /\ freshNext' = NoS
    /\ UNCHANGED <<archived, env>>

(* ---------------- users and the environment (bounded) ---------------- *)

UserCreate(s) ==
    /\ EnvOK /\ s \in UserIds /\ status[s] = "none"
    /\ status' = [status EXCEPT ![s] = "live"]
    /\ harnessHas' = [harnessHas EXCEPT ![s] = TRUE]
    /\ env' = env + 1
    /\ UNCHANGED <<archived, probe, ptr, freshNext>>

\* session_set_orchestrator: CAS ptr = expected -> s (a lost CAS is a 409
\* with no state change, i.e. a stutter).
SetOrch(s) ==
    /\ EnvOK /\ ptr \in Sessions \cup {Pending} /\ ptr # s /\ Admits(s)
    /\ SetPtr(s)
    /\ env' = env + 1
    /\ UNCHANGED <<status, archived, harnessHas, freshNext>>

\* DELETE /sessions/:id[?successor=succ]. A non-pointer delete needs no
\* decision; the pointer's needs a successor (CAS, then delete).
UserDelete(s, succ) ==
    /\ EnvOK /\ Live(s)
    /\ IF s = ptr /\ DeleteGuard
       THEN /\ succ # s /\ Admits(succ)
            /\ SetPtr(succ)
       ELSE /\ succ = s
            /\ UNCHANGED <<ptr, probe>>
    /\ status' = [status EXCEPT ![s] = "gone"]
    /\ env' = env + 1
    /\ UNCHANGED <<archived, harnessHas, freshNext>>

\* DELETE /sessions/:id?replace=fresh on the pointer session.
UserDeleteFresh(s, n) ==
    /\ EnvOK /\ Live(s) /\ s = ptr /\ status[n] = "none" /\ freshNext = NoS
    /\ env' = env + 1
    /\ IF FreshOrdered
       THEN /\ status' = [status EXCEPT ![n] = "live", ![s] = "gone"]
            /\ harnessHas' = [harnessHas EXCEPT ![n] = TRUE]
            /\ SetPtr(n)
            /\ UNCHANGED <<archived, freshNext>>
       ELSE /\ status' = [status EXCEPT ![s] = "gone"]
            /\ freshNext' = n
            /\ UNCHANGED <<archived, harnessHas, probe, ptr>>

\* Archive: archived sessions are janitor-eligible, so same guard as delete.
UserArchive(s, succ) ==
    /\ EnvOK /\ Live(s) /\ ~archived[s]
    /\ IF s = ptr /\ DeleteGuard
       THEN /\ succ # s /\ Admits(succ)
            /\ SetPtr(succ)
       ELSE /\ succ = s
            /\ UNCHANGED <<ptr, probe>>
    /\ archived' = [archived EXCEPT ![s] = TRUE]
    /\ env' = env + 1
    /\ UNCHANGED <<status, harnessHas, freshNext>>

\* The harness loses a session (store corruption, harness-side delete).
HarnessLose(s) ==
    /\ EnvOK /\ Live(s) /\ harnessHas[s]
    /\ harnessHas' = [harnessHas EXCEPT ![s] = FALSE]
    /\ env' = env + 1
    /\ UNCHANGED <<status, archived, probe, ptr, freshNext>>

\* An indeterminate probe (harness down, timeout, a 400 on a foreign id).
ProbeIndeterminate ==
    /\ EnvOK /\ ptr \in Sessions /\ probe # "unknown"
    /\ probe' = "unknown"
    /\ env' = env + 1
    /\ UNCHANGED <<status, archived, harnessHas, ptr, freshNext>>

System ==
    \/ \E s \in Sessions : BackfillDesignate(s)
    \/ BackfillProvision
    \/ ProvisionAny
    \/ ProbeDefinitive
    \/ Heal
    \/ \E s \in Sessions : Cleanup(s) \/ BoardReap(s)
    \/ FreshFinish

Users ==
    \/ \E s \in Sessions : UserCreate(s) \/ SetOrch(s) \/ HarnessLose(s)
    \/ \E s, t \in Sessions : UserDelete(s, t) \/ UserArchive(s, t)
    \/ \E s \in Sessions, n \in ProvIds : UserDeleteFresh(s, n)
    \/ ProbeIndeterminate

Next == System \/ Users

Spec ==
    /\ Init /\ [][Next]_vars
    /\ (ProvisionFair => WF_vars(ProvisionAny))
    /\ WF_vars(BackfillProvision \/ \E s \in Sessions : BackfillDesignate(s))
    /\ WF_vars(ProbeDefinitive)
    /\ WF_vars(Heal)
    /\ WF_vars(FreshFinish)

StateConstraint == env <= MaxEnv

(* ---------------- properties ---------------- *)

\* At most one is structural (ptr is one value). It HAS one: a set pointer
\* always names a live session. Unset/Pending only while being created
\* (backfill, provisioning, a heal's re-provision).
OrchestratorPresent == ptr \in Sessions => Live(ptr)

\* The pointer names only an eligible session.
PtrEligible == ptr \in Sessions => Kind(ptr) = "plain" /\ ~archived[ptr]

\* Once set, the pointer never returns to unset.
NeverUnset == [][ptr # None => ptr' # None]_vars

\* No step deletes the pointer session while it stays the pointer: every
\* deletion of it moves the pointer in the same step.
NoSilentCleanup == [][(ptr \in Sessions /\ Live(ptr) /\ status'[ptr] = "gone") => ptr' # ptr]_vars

\* Heal fires only when the harness really lost the session: healing a
\* live-but-unreachable orchestrator would leave two working ones.
NoHealOnIndeterminate == [][Heal => ~harnessHas[ptr]]_vars

\* Creating a session never moves the pointer.
CreateNeverMovesPtr == [][\A s \in Sessions : UserCreate(s) => ptr' = ptr]_vars

\* The workspace eventually has a live orchestrator, for good.
EventuallyLive == <>[](ptr \in Sessions /\ Live(ptr) /\ harnessHas[ptr])
=============================================================================
