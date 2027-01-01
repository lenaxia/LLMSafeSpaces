------------------------- MODULE SessionIndexReconcile -------------------------
(***************************************************************************
 * The session-index <-> harness anti-entropy protocol (#1340
 * ReconcileSessionIndex, #1850 by-ID probe, #1882 delete propagation,
 * #1901 tombstones) — the formal leg of tsk-marble-rosemary-dines (the
 * workspace 091fa3f6 "Sessions 74/75" ghost rows: 55 non-harness-id
 * count-zero rows + 11 history-bearing harness-deleted subagent rows
 * against a harness holding 8 sessions).
 *
 * ACTORS
 *   harness      HarnessCreate (in-pod spawn, row-less), CreateNew (POST
 *                /sessions/new: harness first, then Register),
 *                HarnessDelete (in-harness delete / child cascade),
 *                StoreReset (the harness store loses every session),
 *                ToggleVis (the #1452 list-invisibility gap).
 *   writers      MessageEvent (a row-creating write for an id the harness
 *                held: pre-ID1 the event-driven upserts; since ID1
 *                (Registry.Create/Observe) the adopter's by-id probe then
 *                Create, or any creator's Create — all may land LATE,
 *                after the delete);
 *                ArbitraryMint (Register on an arbitrary id, including
 *                NON-harness ids: Foreign. Pre-ID1: PUT /seen, PUT
 *                /title, the board sweep, the busy snapshot, usagestream.
 *                ID1 removes every such writer — observations are
 *                update-only and Create needs existence evidence — so it
 *                now stands for the legacy rows they left behind, e.g.
 *                the 55 hex rows).
 *   deleters     DeleteRequest + DeleteEffects (the user REST DELETE,
 *                the agent delete_session / session_delete_bulk through
 *                /internal/v1/session-delete: HardDeleteSession = harness
 *                delete, then the effects tail), with partial failure;
 *                OperatorPurge (the kept-for-operator purge).
 *   reconciler   StartPass (list snapshot), Process (miss counter,
 *                guard, by-ID probe with a per-pass budget, reap /
 *                keep / defer), EndPass.
 *
 * KNOBS (TRUE in the fixed protocol, MC_*.cfg; each NEG flips one)
 *   Probe            reap only on the by-ID probe's definitive verdict
 *                    (FALSE = the pre-#1850 list-only reap).
 *   ProbeDefinitive  a non-harness-shaped id answers DEFINITIVELY absent
 *                    (FALSE = today's 2.x wire: 400 InvalidRequestError,
 *                    classified indeterminate -> reap_deferred_probe
 *                    forever; H1 as observed).
 *   Background       the reconciler runs on its own fair tick (FALSE =
 *                    it runs only while a sidebar view is open, and views
 *                    carry no fairness; H4).
 *   Tombstone        a delete writes a DURABLE tombstone that every
 *                    row-creating writer consults and the reconciler
 *                    reaps through (FALSE = no durable tombstone: today
 *                    the deleted_at mark dies with the hard-deleted row
 *                    and the wsstate tombstone expires after 30 min).
 *   ForeignDeleteOK  the delete path treats a non-harness id as absent
 *                    (idempotent success) instead of failing.
 *   SurfaceKept      a history-bearing row confirmed gone is surfaced to
 *                    the operator (FALSE = metric + Warn only). A surfaced
 *                    row is the "Orphaned (n)" group (GET .../sessions/
 *                    orphaned, session anti-entropy S5): out of the quota
 *                    count (QuotaCounted), purgeable (OperatorPurge).
 *   ProbeKept        a history-bearing row is surfaced only on the by-ID
 *                    probe's definitive gone verdict (FALSE = surfaced on
 *                    the list miss alone: a live list-invisible session is
 *                    listed as orphaned and dropped from the quota; S5
 *                    criterion 3). The code requires the definitive verdict
 *                    on N distinct passes before it surfaces the row; the
 *                    intermediate passes leave the row counted and
 *                    unsurfaced, so surfacing on the first verdict here
 *                    over-approximates the code's behavior.
 *                    the operator (FALSE = metric + Warn only).
 *   ReapTombstones   the reconciler's probe-confirmed reap writes a durable
 *                    tombstone (ID1: Registry.Reap is a state transition;
 *                    FALSE = pre-ID1 DeleteSessionTree, a hard delete that
 *                    leaves no death record). The interface obligation
 *                    behind AE_SessionRuntime's ExternalAuthDelete = FALSE:
 *                    every harness-side death the identity plane confirms
 *                    reaches the runtime plane as a tombstone.
 ***************************************************************************)
EXTENDS Naturals, FiniteSets

CONSTANTS
    S,                \* session ids (model values)
    Foreign,          \* ids that are not harness-shaped (pi-format 32-hex rows)
    Threshold,        \* reconcileMissThreshold (2)
    ProbeBudget,      \* by-ID probes per pass (the bounded pass)
    MaxEnv,           \* bound on environment events (creates, deletes, writes, faults)
    Probe, ProbeDefinitive, Background, Tombstone, ForeignDeleteOK, SurfaceKept,
    ProbeKept, ReapTombstones

ASSUME Foreign \subseteq S /\ Threshold \in 1..3 /\ ProbeBudget \in 1..3 /\ MaxEnv \in Nat

VARIABLES
    h,         \* harness truth per id: "unborn" | "live" | "gone"
    vis,       \* listed by the harness LIST (the #1452 gap when FALSE)
    row,       \* a session_index row exists
    hist,      \* message_count > 0
    fresh,     \* inside reapGraceWindow (15 min)
    tomb,      \* durable tombstone / deleted_at mark
    surfaced,  \* kept-for-operator row shown to the user
    miss,      \* reconcile miss counter (wsstate)
    viewing,   \* a sidebar view is open (the only trigger when ~Background)
    phase,     \* reconciler pass: "idle" | "run"
    snap,      \* the pass's harness-list snapshot
    todo,      \* rows the pass still has to process
    budget,    \* probes left in this pass
    del,       \* delete in flight: "none" | "harnessDone"
    env,       \* environment events spent
    reaped,    \* history: ids the reconciler reaped
    doneDel    \* history: ids whose delete was reported DONE to the caller

vars == <<h, vis, row, hist, fresh, tomb, surfaced, miss, viewing, phase,
          snap, todo, budget, del, env, reaped, doneDel>>

Live(s)    == h[s] = "live"
Counted(s) == row[s] /\ ~tomb[s]           \* the row is visible: deleted_at IS NULL
\* CountTopLevelSessions: deleted_at IS NULL AND orphaned_at IS NULL (S5) --
\* a surfaced (orphaned) row is the operator's call, not a counted session.
QuotaCounted(s) == Counted(s) /\ ~(SurfaceKept /\ surfaced[s])
EnvOK      == env < MaxEnv
Spend      == env' = env + 1

TypeOK ==
    /\ h \in [S -> {"unborn", "live", "gone"}]
    /\ vis \in [S -> BOOLEAN] /\ row \in [S -> BOOLEAN] /\ hist \in [S -> BOOLEAN]
    /\ fresh \in [S -> BOOLEAN] /\ tomb \in [S -> BOOLEAN] /\ surfaced \in [S -> BOOLEAN]
    /\ miss \in [S -> 0..Threshold]
    /\ viewing \in BOOLEAN /\ phase \in {"idle", "run"}
    /\ snap \subseteq S /\ todo \subseteq S /\ budget \in 0..ProbeBudget
    /\ del \in [S -> {"none", "harnessDone"}]
    /\ env \in 0..MaxEnv /\ reaped \subseteq S /\ doneDel \subseteq S
    /\ \A s \in Foreign : h[s] = "unborn"

Init ==
    /\ h = [s \in S |-> "unborn"] /\ vis = [s \in S |-> TRUE]
    /\ row = [s \in S |-> FALSE] /\ hist = [s \in S |-> FALSE]
    /\ fresh = [s \in S |-> FALSE] /\ tomb = [s \in S |-> FALSE]
    /\ surfaced = [s \in S |-> FALSE] /\ miss = [s \in S |-> 0]
    /\ viewing = FALSE /\ phase = "idle" /\ snap = {} /\ todo = {} /\ budget = 0
    /\ del = [s \in S |-> "none"] /\ env = 0 /\ reaped = {} /\ doneDel = {}

\* A fresh harness id the platform has never seen (ids are never reused).
NewId(s) == s \notin Foreign /\ h[s] = "unborn" /\ ~row[s] /\ ~tomb[s] /\ s \notin reaped

(* ---------------------------- harness ---------------------------- *)
HarnessCreate(s) ==       \* in-pod spawn (create_session, task subagent): no row yet
    /\ EnvOK /\ NewId(s) /\ Spend
    /\ h' = [h EXCEPT ![s] = "live"]
    /\ UNCHANGED <<vis, row, hist, fresh, tomb, surfaced, miss, viewing, phase, snap, todo, budget, del, reaped, doneDel>>

CreateNew(s) ==           \* POST /sessions/new: EnsureSession creates, THEN Register
    /\ EnvOK /\ NewId(s) /\ Spend
    /\ h' = [h EXCEPT ![s] = "live"]
    /\ row' = [row EXCEPT ![s] = TRUE] /\ fresh' = [fresh EXCEPT ![s] = TRUE]
    /\ UNCHANGED <<vis, hist, tomb, surfaced, miss, viewing, phase, snap, todo, budget, del, reaped, doneDel>>

HarnessDelete(s) ==       \* deleted inside the harness (TUI, parent cascade): no platform effect
    /\ EnvOK /\ Live(s) /\ Spend
    /\ h' = [h EXCEPT ![s] = "gone"]
    /\ UNCHANGED <<vis, row, hist, fresh, tomb, surfaced, miss, viewing, phase, snap, todo, budget, del, reaped, doneDel>>

StoreReset ==             \* the harness store loses every session
    /\ EnvOK /\ \E s \in S : Live(s) /\ Spend
    /\ h' = [s \in S |-> IF Live(s) THEN "gone" ELSE h[s]]
    /\ UNCHANGED <<vis, row, hist, fresh, tomb, surfaced, miss, viewing, phase, snap, todo, budget, del, reaped, doneDel>>

ToggleVis(s) ==           \* the harness LIST omits / re-lists a session (#1452)
    /\ EnvOK /\ Spend
    /\ vis' = [vis EXCEPT ![s] = ~vis[s]]
    /\ UNCHANGED <<h, row, hist, fresh, tomb, surfaced, miss, viewing, phase, snap, todo, budget, del, reaped, doneDel>>

(* ----------------------------- writers ----------------------------- *)
\* Every row-creating writer consults the durable tombstone (fixed) — with
\* ~Tombstone no durable mark exists, so the consult is vacuous.
WriterAdmits(s) == ~(Tombstone /\ tomb[s])

MessageEvent(s) ==        \* event-driven upsert; emitted while live, may land late
    /\ EnvOK /\ s \notin Foreign /\ h[s] # "unborn" /\ WriterAdmits(s) /\ Spend
    /\ row' = [row EXCEPT ![s] = TRUE] /\ hist' = [hist EXCEPT ![s] = TRUE]
    /\ fresh' = [fresh EXCEPT ![s] = IF row[s] THEN fresh[s] ELSE TRUE]
    /\ UNCHANGED <<h, vis, tomb, surfaced, miss, viewing, phase, snap, todo, budget, del, reaped, doneDel>>

ArbitraryMint(s) ==       \* Register(any id): /seen, /title, board sweep, pod register
    /\ EnvOK /\ ~row[s] /\ WriterAdmits(s) /\ s \notin reaped /\ Spend
    /\ row' = [row EXCEPT ![s] = TRUE] /\ fresh' = [fresh EXCEPT ![s] = TRUE]
    /\ UNCHANGED <<h, vis, hist, tomb, surfaced, miss, viewing, phase, snap, todo, budget, del, reaped, doneDel>>

GraceLapse(s) ==          \* reapGraceWindow elapses (time; fair)
    /\ fresh[s]
    /\ fresh' = [fresh EXCEPT ![s] = FALSE]
    /\ UNCHANGED <<h, vis, row, hist, tomb, surfaced, miss, viewing, phase, snap, todo, budget, del, env, reaped, doneDel>>

(* ----------------------------- deletes ----------------------------- *)
\* Step 1: HardDeleteSession's harness leg. A live session dies; an absent
\* ses_ id is the idempotent 404 success (#2176); a non-harness id is a 400
\* — success only under ForeignDeleteOK, else the caller is told FAILED
\* (no effects, no row change). A transient failure is the same no-op.
DeleteRequest(s) ==
    /\ EnvOK /\ Counted(s) /\ del[s] = "none" /\ Spend
    /\ IF s \in Foreign /\ ~ForeignDeleteOK
         THEN UNCHANGED <<h, del>>
         ELSE /\ h' = [h EXCEPT ![s] = IF Live(s) THEN "gone" ELSE h[s]]
              /\ del' = [del EXCEPT ![s] = "harnessDone"]
    /\ UNCHANGED <<vis, row, hist, fresh, tomb, surfaced, miss, viewing, phase, snap, todo, budget, reaped, doneDel>>

\* Step 2: the PropagateSessionDeleted tail, success.
DeleteEffects(s) ==
    /\ del[s] = "harnessDone"
    /\ del' = [del EXCEPT ![s] = "none"]
    /\ row' = [row EXCEPT ![s] = FALSE]
    /\ tomb' = [tomb EXCEPT ![s] = Tombstone]
    /\ miss' = [miss EXCEPT ![s] = 0]
    /\ doneDel' = doneDel \cup {s}
    /\ UNCHANGED <<h, vis, hist, fresh, surfaced, viewing, phase, snap, todo, budget, env, reaped>>

\* Step 2, partial: the tombstone committed but a row survives it. Fixed
\* (S4): TombstoneSessionTree writes the tombstone and removes the rows
\* in one statement, so this is the writer that raced the commit (its
\* gate read ran before the tombstone was visible); the row lingers
\* hidden and uncounted and the reconciler hard-cleans it. Unfixed:
\* nothing durable landed but the caller is still told DONE (pre-S4 the
\* tail's errors were logged and HardDeleteSession returned nil).
DeleteEffectsPartial(s) ==
    /\ EnvOK /\ del[s] = "harnessDone" /\ Spend
    /\ del' = [del EXCEPT ![s] = "none"]
    /\ tomb' = [tomb EXCEPT ![s] = Tombstone]
    /\ doneDel' = doneDel \cup {s}
    /\ UNCHANGED <<h, vis, row, hist, fresh, surfaced, miss, viewing, phase, snap, todo, budget, reaped>>

\* Step 2, fault (S4 criterion 2): the tail's DB write did not commit —
\* nothing durable landed, the row is untouched, and the caller is told
\* FAILED, not done (HardDeleteSession returns the error; the harness
\* delete is idempotent, so a retry re-enters DeleteRequest). Without a
\* durable tombstone there is no commit point to fail on: the unfixed
\* tail swallows its errors, which is DeleteEffectsPartial's done.
DeleteEffectsFault(s) ==
    /\ Tombstone /\ EnvOK /\ del[s] = "harnessDone" /\ Spend
    /\ del' = [del EXCEPT ![s] = "none"]
    /\ UNCHANGED <<h, vis, row, hist, fresh, tomb, surfaced, miss, viewing, phase, snap, todo, budget, reaped, doneDel>>

OperatorPurge(s) ==       \* the kept-for-operator purge (a user act: no fairness)
    /\ surfaced[s] /\ row[s] /\ ~Live(s)
    /\ row' = [row EXCEPT ![s] = FALSE] /\ tomb' = [tomb EXCEPT ![s] = TRUE]
    /\ surfaced' = [surfaced EXCEPT ![s] = FALSE]
    /\ doneDel' = doneDel \cup {s}
    /\ UNCHANGED <<h, vis, hist, fresh, miss, viewing, phase, snap, todo, budget, del, env, reaped>>

SidebarView == viewing' = ~viewing
    /\ UNCHANGED <<h, vis, row, hist, fresh, tomb, surfaced, miss, phase, snap, todo, budget, del, env, reaped, doneDel>>

(* ---------------------------- reconciler ---------------------------- *)
StartPass ==
    /\ phase = "idle" /\ (Background \/ viewing)
    /\ \E s \in S : row[s]
    /\ phase' = "run"
    /\ snap' = {s \in S : Live(s) /\ vis[s]}
    /\ todo' = {s \in S : row[s]}
    /\ budget' = ProbeBudget
    /\ UNCHANGED <<h, vis, row, hist, fresh, tomb, surfaced, miss, viewing, del, env, reaped, doneDel>>

\* A row the guard admits for deletion: count-zero past the grace, or
\* tombstoned (fixed only: pre-S4 deleted_at rows were filtered out of the
\* pass's ListByWorkspace and never reached; S4's hard-clean branch in
\* Process now removes a tombstoned row before this class is consulted).
ReapClass(s) == (~hist[s] /\ ~fresh[s]) \/ (Tombstone /\ tomb[s])
KeepClass(s) == hist[s] /\ ~(Tombstone /\ tomb[s])

\* The by-ID probe verdict: "live" | "gone" | "indeterminate".
Verdict(s) ==
    IF Live(s) THEN "live"
    ELSE IF s \in Foreign /\ ~ProbeDefinitive THEN "indeterminate"
    ELSE "gone"

Done(s) == todo' = todo \ {s}

Process(s) ==
    /\ phase = "run" /\ s \in todo
    /\ Done(s)
    /\ UNCHANGED <<h, vis, hist, fresh, viewing, phase, snap, del, env, doneDel>>
    /\ IF ~row[s] THEN                                    \* deleted meanwhile
            UNCHANGED <<row, tomb, surfaced, miss, budget, reaped>>
       ELSE IF Tombstone /\ tomb[s] THEN                  \* S4 hard-clean: a tombstone is
            /\ row' = [row EXCEPT ![s] = FALSE]                \* a definitive "gone" (TombNeverLive):
            /\ miss' = [miss EXCEPT ![s] = 0]                  \* no list, threshold, probe or
            /\ reaped' = reaped \cup {s}                      \* history guard
            /\ UNCHANGED <<tomb, surfaced, budget>>
       ELSE IF s \in snap THEN                             \* listed: present
            /\ miss' = [miss EXCEPT ![s] = 0]
            /\ UNCHANGED <<row, tomb, surfaced, budget, reaped>>
       ELSE IF miss[s] + 1 < Threshold THEN                \* first absences
            /\ miss' = [miss EXCEPT ![s] = miss[s] + 1]
            /\ UNCHANGED <<row, tomb, surfaced, budget, reaped>>
       ELSE IF ~ReapClass(s) /\ ~KeepClass(s) THEN         \* kept_spawn_window
            /\ miss' = [miss EXCEPT ![s] = Threshold]
            /\ UNCHANGED <<row, tomb, surfaced, budget, reaped>>
       ELSE IF ~Probe THEN                                 \* pre-#1850: the list alone decides
            IF ReapClass(s)
              THEN /\ row' = [row EXCEPT ![s] = FALSE] /\ miss' = [miss EXCEPT ![s] = 0]
                   /\ reaped' = reaped \cup {s}
                   /\ UNCHANGED <<tomb, surfaced, budget>>
              ELSE /\ miss' = [miss EXCEPT ![s] = Threshold]   \* kept, never surfaced
                   /\ UNCHANGED <<row, tomb, surfaced, budget, reaped>>
       ELSE IF KeepClass(s) /\ ~ProbeKept THEN             \* surfaced on the list alone
            /\ miss' = [miss EXCEPT ![s] = Threshold]
            /\ surfaced' = [surfaced EXCEPT ![s] = SurfaceKept]
            /\ UNCHANGED <<row, tomb, budget, reaped>>
       ELSE IF KeepClass(s) /\ surfaced[s] THEN            \* decided: never re-probed
            /\ miss' = [miss EXCEPT ![s] = Threshold]          \* (modeling finding F1)
            /\ UNCHANGED <<row, tomb, surfaced, budget, reaped>>
       ELSE IF budget = 0 THEN                             \* pass budget spent: next pass
            /\ miss' = [miss EXCEPT ![s] = Threshold]
            /\ UNCHANGED <<row, tomb, surfaced, budget, reaped>>
       ELSE IF Verdict(s) = "live" THEN                    \* reap_vetoed_live
            /\ budget' = budget - 1 /\ miss' = [miss EXCEPT ![s] = 0]
            /\ UNCHANGED <<row, tomb, surfaced, reaped>>
       ELSE IF Verdict(s) = "indeterminate" THEN           \* reap_deferred_probe
            /\ budget' = budget - 1 /\ miss' = [miss EXCEPT ![s] = Threshold]
            /\ UNCHANGED <<row, tomb, surfaced, reaped>>
       ELSE IF ReapClass(s) THEN                           \* definitive gone: reaped;
            /\ budget' = budget - 1                              \* ID1's Registry.Reap
            /\ row' = [row EXCEPT ![s] = FALSE] /\ miss' = [miss EXCEPT ![s] = 0]
            /\ tomb' = [tomb EXCEPT ![s] = tomb[s] \/ (Tombstone /\ ReapTombstones)]
            /\ reaped' = reaped \cup {s}                         \* tombstones the death
            /\ UNCHANGED surfaced
       ELSE                                                \* kept_for_operator
            /\ budget' = budget - 1 /\ miss' = [miss EXCEPT ![s] = Threshold]
            /\ surfaced' = [surfaced EXCEPT ![s] = SurfaceKept]
            /\ UNCHANGED <<row, tomb, reaped>>

EndPass ==
    /\ phase = "run" /\ todo = {}
    /\ phase' = "idle" /\ snap' = {} /\ budget' = 0
    /\ UNCHANGED <<h, vis, row, hist, fresh, tomb, surfaced, miss, viewing, todo, del, env, reaped, doneDel>>

Reconcile == StartPass \/ EndPass \/ \E s \in S : Process(s)

Env ==
    \/ StoreReset \/ SidebarView
    \/ \E s \in S :
         \/ HarnessCreate(s) \/ CreateNew(s) \/ HarnessDelete(s) \/ ToggleVis(s)
         \/ MessageEvent(s) \/ ArbitraryMint(s)
         \/ DeleteRequest(s) \/ DeleteEffectsPartial(s) \/ DeleteEffectsFault(s)
         \/ OperatorPurge(s)

Next == Env \/ Reconcile \/ \E s \in S : GraceLapse(s) \/ DeleteEffects(s)

\* WF on the reconciler (the background tick; vacuous under ~Background
\* when no view is open — SidebarView carries NO fairness), on the clock
\* (grace lapse) and on the in-flight delete's tail.
Fairness ==
    /\ WF_vars(StartPass) /\ WF_vars(EndPass)
    /\ \A s \in S : WF_vars(Process(s)) /\ WF_vars(GraceLapse(s)) /\ WF_vars(DeleteEffects(s))

Spec == Init /\ [][Next]_vars /\ Fairness

(* ----------------------------- properties ----------------------------- *)
\* SAFETY: the reconciler never deletes the index row of a live session.
\* (Harness ids are never reused, so a live reaped id stays visible here.)
NoLiveReap == \A s \in reaped : ~Live(s)

\* SAFETY (ID1): every row the reconciler reaped on its own verdict carries
\* a durable tombstone — a confirmed harness death is never a silently
\* missing row (the runtime plane reads tombstone = Gone, absent =
\* Indeterminate). The pre-#1850 list-only reap (~Probe) is excluded: it
\* is a different, unsafe protocol with its own NEG.
ReapedTombstoned == Probe => \A s \in reaped : tomb[s]

\* SAFETY: a tombstoned id is never a live session (harness ids are never
\* reused, and a tombstone lands only after the harness side is gone) —
\* what lets the pass hard-clean a tombstoned row without a probe.
TombNeverLive == \A s \in S : tomb[s] => ~Live(s)

\* LIVENESS: no ghost survives — every row is backed by a live session or
\* is a history-bearing un-tombstoned row (the operator's call).
Ghost(s) == row[s] /\ ~Live(s) /\ ~KeepClass(s)
EventuallyConverges == <>[](\A s \in S : ~Ghost(s))

\* SAFETY (S5 criterion 3): a live session is never surfaced as orphaned,
\* so it is never dropped from the quota count or offered to the purge.
\* (Harness ids are never reused and "gone" is terminal.)
NoLiveOrphaned == \A s \in S : surfaced[s] => ~Live(s)

\* LIVENESS: the quota eventually counts only live sessions -- every row
\* that is neither live nor surfaced is reaped or surfaced (S5 criterion 2).
QuotaCountsOnlyReal == <>[](\A s \in S : QuotaCounted(s) => Live(s))

\* LIVENESS: a delete reported DONE never leaves a counted row behind.
DeleteTombstones == <>[](\A s \in doneDel : ~Counted(s))

StateConstraint == env <= MaxEnv

=============================================================================
