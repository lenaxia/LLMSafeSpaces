------------------------------ MODULE AntiEntropy ------------------------------
(***************************************************************************
 * The GENERIC platform <-> source-of-truth anti-entropy protocol: one
 * reconcile model that every state plane of the consolidation design
 * (worklog "session anti-entropy consolidation", tsk-glassy-snorkel-rockets)
 * instantiates. It is SessionIndexReconcile.tla (tsk-marble-rosemary-dines,
 * PR #2610) with the session-index specifics lifted into plane-shape
 * constants and the defenses kept as knobs:
 *
 *   SessionIndexReconcile.tla   session identity plane (session_index rows
 *                               <-> harness sessions); a thin INSTANCE of
 *                               this module with the original constants,
 *                               variables, configs and counterexamples
 *   AE_ConfigDelivery.tla       config delivery plane (desired manifest
 *                               entry <-> rendered file <-> loaded harness)
 *   AE_WorkspaceLifecycle.tla   workspace lifecycle plane (CR <-> pod,
 *                               CR <-> DB row)
 *   AE_SessionRuntime.tla       session runtime plane (session liveness
 *                               <-> claims / subscriptions / asks)
 *
 * VOCABULARY (generic name -- what each plane maps it to)
 *   key  s \in S       one mirrored entity (a session; a config entry; a
 *                      workspace's pod or DB row; a claim or an ask)
 *   auth[s]            the SOURCE OF TRUTH: "unborn" | "live" | "gone"
 *   mir[s]             the MIRROR entry the platform keeps (index row;
 *                      rendered config entry; pod / DB row; claim / ask)
 *   eff[s]             TwoLevel planes only: the mirror's EFFECT in a
 *                      running process (what opencode has loaded). It
 *                      follows mir only through a restart / dispose.
 *   vis[s]             the HINT is complete for s (harness LIST, the
 *                      delivered manifest batch, the watcher cache)
 *   tomb[s]            the DURABLE tombstone (deleted_at / session
 *                      tombstone / CR phase / manifest removal record)
 *   conv               TwoLevel planes only: the loop REPORTS applied
 *                      state == desired (CRD status.secretsDelivery)
 *
 * DEFENSE KNOBS (TRUE in every MC_*.cfg; each NEG_*.cfg flips exactly one)
 *   Probe              a removal needs the by-key probe's definitive
 *                      verdict; a hint miss alone never removes
 *   ProbeDefinitive    a key the authority can never hold (Foreign)
 *                      gets a definitive "gone"
 *   Background         a fair background tick (FALSE = only an unfair
 *                      trigger: a sidebar view, a notify)
 *   Tombstone          deletes write a durable tombstone; every writer
 *                      consults it; the reconciler reaps through it
 *   ForeignDeleteOK    the delete path treats a Foreign key as absent
 *   SurfaceKept        a confirmed-gone Keep-class entry is surfaced; a
 *                      surfaced entry leaves the quota (QuotaCounted) and
 *                      is the operator's to purge (session anti-entropy S5)
 *   ProbeKept          a Keep-class entry is surfaced only on the probe's
 *                      definitive gone verdict (FALSE = surfaced on the
 *                      hint miss alone, so a live hint-invisible entry is
 *                      surfaced and dropped from the quota; S5). TRUE is
 *                      the pre-S5 behavior of every plane, so the planes
 *                      that never surface set it TRUE too
 *   SkipDecided        a decided (surfaced kept) entry never spends the
 *                      probe budget again (TLC finding F1)
 *   ReapTombstones     a probe-confirmed removal also writes the durable
 *                      tombstone (session anti-entropy ID1, #2714: the
 *                      registry's Reap is a state transition; FALSE = a
 *                      hard delete that leaves no death record). TRUE
 *                      only on the identity plane, whose removal is a
 *                      registry transition; the other planes' removals
 *                      write no registry tombstone, so their configs set
 *                      it FALSE
 *   ScanTombstoned     the pass visits tombstoned entries whose mirror
 *                      lingers (FALSE = they are filtered out of the scan)
 *   ApplyRemoves       a confirmed-gone entry is REMOVED from the mirror
 *                      (FALSE = add-only apply)
 *   HintFromAuthority  the hint comes from the authority alone (FALSE =
 *                      the hint is unioned with the mirror itself)
 *   Rotate             a key just probed (vetoed live or deferred) yields
 *                      its next probe slot to the others: oldest-probed
 *                      first (TLC finding F2, below)
 *   HonorRestart       TwoLevel: the loop restarts / disposes the process
 *                      when the applied set changed, and reports converged
 *                      only once the effect matches (FALSE = restart-
 *                      required is dropped; the report is file-level)
 *
 * PLANE SHAPE (fixed per plane, never flipped by a NEG)
 *   Adopt              the reconciler creates the mirror for a live,
 *                      hinted key that has none (lost-create repair; the
 *                      config apply; the controller's pod create)
 *   TwoLevel           the plane has an effect level (eff, conv, Reload)
 *   GoneNeedsTomb      the probe can prove death only from a durable
 *                      tombstone (the runtime plane reads the registry)
 *   ExternalAuthDelete the authority can die outside the platform's
 *                      delete path (harness-side delete, TTL termination)
 *   LateWriters        mirror writers that may land after the authority
 *                      died (event upserts, a dead session's late call)
 *   HistWriters        late writes add Keep-protecting history
 *   ArbitraryWriters   writers that mint a mirror for ANY key, including
 *                      keys the authority never held
 *   TombCommit         the durable tombstone is the delete's single commit
 *                      point (session anti-entropy S4, #2706): the tail
 *                      either commits it or reports FAILED
 *                      (DeleteEffectsFault), and the pass hard-cleans a
 *                      tombstoned mirror without a probe (TombNeverLive)
 ***************************************************************************)
EXTENDS Naturals, FiniteSets

CONSTANTS
    S,                \* keys (model values)
    Foreign,          \* keys the authority can never hold
    Threshold,        \* consecutive hint misses before the probe
    ProbeBudget,      \* probes per pass (the bounded pass)
    MaxEnv,           \* bound on environment events
    Probe, ProbeDefinitive, Background, Tombstone, ForeignDeleteOK, SurfaceKept,
    SkipDecided, ReapTombstones, ProbeKept, ScanTombstoned, ApplyRemoves, HintFromAuthority, HonorRestart,
    Rotate, Adopt, TwoLevel, GoneNeedsTomb, ExternalAuthDelete,
    LateWriters, HistWriters, ArbitraryWriters, TombCommit

ASSUME Foreign \subseteq S /\ Threshold \in 1..3 /\ ProbeBudget \in 1..3 /\ MaxEnv \in Nat

VARIABLES
    auth,      \* source of truth per key: "unborn" | "live" | "gone"
    vis,       \* the hint lists the key
    mir,       \* a mirror entry exists
    hist,      \* the mirror carries history the guard protects (Keep class)
    fresh,     \* inside the reap grace window
    tomb,      \* durable tombstone
    surfaced,  \* Keep-class entry shown to the operator
    miss,      \* consecutive hint misses
    viewing,   \* the unfair trigger is open (sidebar view / notify)
    phase,     \* reconciler pass: "idle" | "run"
    snap,      \* the pass's hint snapshot
    todo,      \* keys the pass still has to process
    budget,    \* probes left in this pass
    del,       \* platform delete in flight: "none" | "authDone"
    env,       \* environment events spent
    reaped,    \* history: keys the reconciler removed from the mirror
    doneDel,   \* history: keys whose delete was reported DONE
    eff,       \* TwoLevel: loaded in the running process
    conv,      \* TwoLevel: the loop reports applied == desired
    recent     \* Rotate: keys probed (vetoed / deferred) since their last turn

vars == <<auth, vis, mir, hist, fresh, tomb, surfaced, miss, viewing, phase,
          snap, todo, budget, del, env, reaped, doneDel, eff, conv, recent>>

Live(s)    == auth[s] = "live"
Counted(s) == mir[s] /\ ~tomb[s]            \* the quota / list view of the mirror
\* The quota count (S5: CountTopLevelSessions adds orphaned_at IS NULL): a
\* surfaced entry is the operator's call, not a counted one.
QuotaCounted(s) == Counted(s) /\ ~(SurfaceKept /\ surfaced[s])
EnvOK      == env < MaxEnv
Spend      == env' = env + 1

TypeOK ==
    /\ auth \in [S -> {"unborn", "live", "gone"}]
    /\ vis \in [S -> BOOLEAN] /\ mir \in [S -> BOOLEAN] /\ hist \in [S -> BOOLEAN]
    /\ fresh \in [S -> BOOLEAN] /\ tomb \in [S -> BOOLEAN] /\ surfaced \in [S -> BOOLEAN]
    /\ miss \in [S -> 0..Threshold]
    /\ viewing \in BOOLEAN /\ phase \in {"idle", "run"}
    /\ snap \subseteq S /\ todo \subseteq S /\ budget \in 0..ProbeBudget
    /\ del \in [S -> {"none", "authDone"}]
    /\ env \in 0..MaxEnv /\ reaped \subseteq S /\ doneDel \subseteq S
    /\ eff \in [S -> BOOLEAN] /\ conv \in BOOLEAN /\ recent \subseteq S
    /\ ~Rotate => recent = {}
    /\ \A s \in Foreign : auth[s] = "unborn"
    /\ ~TwoLevel => (\A s \in S : ~eff[s]) /\ ~conv

Init ==
    /\ auth = [s \in S |-> "unborn"] /\ vis = [s \in S |-> TRUE]
    /\ mir = [s \in S |-> FALSE] /\ hist = [s \in S |-> FALSE]
    /\ fresh = [s \in S |-> FALSE] /\ tomb = [s \in S |-> FALSE]
    /\ surfaced = [s \in S |-> FALSE] /\ miss = [s \in S |-> 0]
    /\ viewing = FALSE /\ phase = "idle" /\ snap = {} /\ todo = {} /\ budget = 0
    /\ del = [s \in S |-> "none"] /\ env = 0 /\ reaped = {} /\ doneDel = {}
    /\ eff = [s \in S |-> FALSE] /\ conv = FALSE /\ recent = {}

\* A fresh key the platform has never seen (keys are never reused).
NewId(s) == s \notin Foreign /\ auth[s] = "unborn" /\ ~mir[s] /\ ~tomb[s] /\ s \notin reaped

\* Any change to the source of truth withdraws a converged report.
Unconv == conv' = FALSE

(* --------------------------- source of truth --------------------------- *)
AuthCreate(s) ==          \* born with no mirror (in-pod spawn; a desired entry added; a CR created)
    /\ EnvOK /\ NewId(s) /\ Spend
    /\ auth' = [auth EXCEPT ![s] = "live"] /\ Unconv
    /\ UNCHANGED <<vis, mir, hist, fresh, tomb, surfaced, miss, viewing, phase, snap, todo, budget, del, reaped, doneDel, eff, recent>>

AuthCreateMirrored(s) ==  \* the single writer API: authority first, THEN the mirror
    /\ EnvOK /\ NewId(s) /\ Spend
    /\ auth' = [auth EXCEPT ![s] = "live"] /\ Unconv
    /\ mir' = [mir EXCEPT ![s] = TRUE] /\ fresh' = [fresh EXCEPT ![s] = TRUE]
    /\ UNCHANGED <<vis, hist, tomb, surfaced, miss, viewing, phase, snap, todo, budget, del, reaped, doneDel, eff, recent>>

AuthDelete(s) ==          \* dies outside the platform's delete path: no platform effect
    /\ ExternalAuthDelete /\ EnvOK /\ Live(s) /\ Spend
    /\ auth' = [auth EXCEPT ![s] = "gone"] /\ Unconv
    /\ UNCHANGED <<vis, mir, hist, fresh, tomb, surfaced, miss, viewing, phase, snap, todo, budget, del, reaped, doneDel, eff, recent>>

AuthReset ==              \* the authority loses every key at once
    /\ ExternalAuthDelete /\ EnvOK /\ \E s \in S : Live(s) /\ Spend
    /\ auth' = [s \in S |-> IF Live(s) THEN "gone" ELSE auth[s]] /\ Unconv
    /\ UNCHANGED <<vis, mir, hist, fresh, tomb, surfaced, miss, viewing, phase, snap, todo, budget, del, reaped, doneDel, eff, recent>>

HintFlap(s) ==            \* the hint omits / re-lists a key
    /\ EnvOK /\ Spend
    /\ vis' = [vis EXCEPT ![s] = ~vis[s]]
    /\ UNCHANGED <<auth, mir, hist, fresh, tomb, surfaced, miss, viewing, phase, snap, todo, budget, del, reaped, doneDel, eff, conv, recent>>

(* ------------------------------- writers ------------------------------- *)
\* Every mirror writer consults the durable tombstone (vacuous when ~Tombstone).
WriterAdmits(s) == ~(Tombstone /\ tomb[s])

LateWrite(s) ==           \* emitted while live, may land after the death
    /\ LateWriters /\ EnvOK /\ s \notin Foreign /\ auth[s] # "unborn" /\ WriterAdmits(s)
    /\ HistWriters \/ ~mir[s]
    /\ Spend
    /\ mir' = [mir EXCEPT ![s] = TRUE] /\ hist' = [hist EXCEPT ![s] = HistWriters \/ hist[s]]
    /\ fresh' = [fresh EXCEPT ![s] = IF mir[s] THEN fresh[s] ELSE TRUE]
    /\ UNCHANGED <<auth, vis, tomb, surfaced, miss, viewing, phase, snap, todo, budget, del, reaped, doneDel, eff, conv, recent>>

ArbitraryWrite(s) ==      \* a writer that mints a mirror for ANY key
    /\ ArbitraryWriters /\ EnvOK /\ ~mir[s] /\ WriterAdmits(s) /\ s \notin reaped /\ Spend
    /\ mir' = [mir EXCEPT ![s] = TRUE] /\ fresh' = [fresh EXCEPT ![s] = TRUE]
    /\ UNCHANGED <<auth, vis, hist, tomb, surfaced, miss, viewing, phase, snap, todo, budget, del, reaped, doneDel, eff, conv, recent>>

GraceLapse(s) ==          \* the reap grace elapses (time; fair)
    /\ fresh[s]
    /\ fresh' = [fresh EXCEPT ![s] = FALSE]
    /\ UNCHANGED <<auth, vis, mir, hist, tomb, surfaced, miss, viewing, phase, snap, todo, budget, del, env, reaped, doneDel, eff, conv, recent>>

(* ------------------------------- deletes ------------------------------- *)
\* Step 1, the authority leg. A Foreign key fails the delete unless
\* ForeignDeleteOK (no effects, nothing changes; the caller is told FAILED).
DeleteRequest(s) ==
    /\ EnvOK /\ Counted(s) /\ del[s] = "none" /\ Spend
    /\ IF s \in Foreign /\ ~ForeignDeleteOK
         THEN UNCHANGED <<auth, del, conv>>
         ELSE /\ auth' = [auth EXCEPT ![s] = IF Live(s) THEN "gone" ELSE auth[s]]
              /\ del' = [del EXCEPT ![s] = "authDone"] /\ Unconv
    /\ UNCHANGED <<vis, mir, hist, fresh, tomb, surfaced, miss, viewing, phase, snap, todo, budget, reaped, doneDel, eff, recent>>

\* Step 2, the effects tail (mirror removal / the lifecycle event), success.
DeleteEffects(s) ==
    /\ del[s] = "authDone"
    /\ del' = [del EXCEPT ![s] = "none"]
    /\ mir' = [mir EXCEPT ![s] = FALSE]
    /\ tomb' = [tomb EXCEPT ![s] = Tombstone]
    /\ miss' = [miss EXCEPT ![s] = 0]
    /\ doneDel' = doneDel \cup {s}
    /\ UNCHANGED <<auth, vis, hist, fresh, surfaced, viewing, phase, snap, todo, budget, env, reaped, eff, conv, recent>>

\* Step 2, partial failure: the mirror removal is lost. Fixed: the durable
\* tombstone is the commit point and the mirror lingers until the reconciler
\* finishes it. Unfixed: nothing durable landed, the caller is told DONE.
DeleteEffectsPartial(s) ==
    /\ EnvOK /\ del[s] = "authDone" /\ Spend
    /\ del' = [del EXCEPT ![s] = "none"]
    /\ tomb' = [tomb EXCEPT ![s] = Tombstone]
    /\ doneDel' = doneDel \cup {s}
    /\ UNCHANGED <<auth, vis, mir, hist, fresh, surfaced, miss, viewing, phase, snap, todo, budget, reaped, eff, conv, recent>>

\* Step 2, fault (TombCommit planes): the tail's write did not commit —
\* nothing durable landed, the mirror is untouched, and the caller is told
\* FAILED, not done (the authority delete is idempotent: a retry re-enters
\* DeleteRequest). Without a durable tombstone there is no commit point to
\* fail on: the unfixed tail swallows its errors (DeleteEffectsPartial).
DeleteEffectsFault(s) ==
    /\ TombCommit /\ Tombstone /\ EnvOK /\ del[s] = "authDone" /\ Spend
    /\ del' = [del EXCEPT ![s] = "none"]
    /\ UNCHANGED <<auth, vis, mir, hist, fresh, tomb, surfaced, miss, viewing, phase, snap, todo, budget, reaped, doneDel, eff, conv, recent>>

OperatorPurge(s) ==       \* the operator's call on a surfaced Keep entry (no fairness)
    /\ surfaced[s] /\ mir[s] /\ ~Live(s)
    /\ mir' = [mir EXCEPT ![s] = FALSE] /\ tomb' = [tomb EXCEPT ![s] = TRUE]
    /\ surfaced' = [surfaced EXCEPT ![s] = FALSE]
    /\ doneDel' = doneDel \cup {s}
    /\ UNCHANGED <<auth, vis, hist, fresh, miss, viewing, phase, snap, todo, budget, del, env, reaped, eff, conv, recent>>

Trigger == viewing' = ~viewing    \* the unfair trigger (sidebar view / notify)
    /\ UNCHANGED <<auth, vis, mir, hist, fresh, tomb, surfaced, miss, phase, snap, todo, budget, del, env, reaped, doneDel, eff, conv, recent>>

Reload ==                 \* TwoLevel: a manual reload / pod restart loads the file
    /\ TwoLevel /\ EnvOK /\ eff # mir /\ Spend
    /\ eff' = mir
    /\ UNCHANGED <<auth, vis, mir, hist, fresh, tomb, surfaced, miss, viewing, phase, snap, todo, budget, del, reaped, doneDel, conv, recent>>

(* ------------------------------ reconciler ------------------------------ *)
Adoptable(s) == Adopt /\ ~mir[s] /\ WriterAdmits(s)

StartPass ==
    /\ phase = "idle" /\ (Background \/ viewing)
    /\ \E s \in S : mir[s] \/ (Adoptable(s) /\ Live(s) /\ vis[s])
    /\ LET hint == {s \in S : Live(s) /\ vis[s]}
                   \cup (IF HintFromAuthority THEN {} ELSE {s \in S : mir[s]})
       IN /\ snap' = hint
          /\ todo' = {s \in S : mir[s] /\ (ScanTombstoned \/ ~tomb[s])}
                     \cup {s \in hint : Adoptable(s)}
    /\ phase' = "run" /\ budget' = ProbeBudget /\ Unconv
    /\ UNCHANGED <<auth, vis, mir, hist, fresh, tomb, surfaced, miss, viewing, del, env, reaped, doneDel, eff, recent>>

ReapClass(s) == (~hist[s] /\ ~fresh[s]) \/ (Tombstone /\ tomb[s])
KeepClass(s) == hist[s] /\ ~(Tombstone /\ tomb[s])

\* The by-key probe verdict: "live" | "gone" | "indeterminate".
Verdict(s) ==
    IF Live(s) THEN "live"
    ELSE IF s \in Foreign /\ ~ProbeDefinitive THEN "indeterminate"
    ELSE IF GoneNeedsTomb /\ ~tomb[s] THEN "indeterminate"
    ELSE "gone"

Done(s) == todo' = todo \ {s}

Remove(s) ==
    /\ mir' = [mir EXCEPT ![s] = FALSE] /\ miss' = [miss EXCEPT ![s] = 0]
    /\ reaped' = reaped \cup {s}

Park(s) == miss' = [miss EXCEPT ![s] = Threshold]

\* The key reaches the probe arms (past the hard-clean, hint, threshold,
\* grace, the list-only and the decided arms).
ProbeTurn(s) ==
    /\ mir[s] /\ ~(TombCommit /\ Tombstone /\ tomb[s]) /\ s \notin snap
    /\ ~(miss[s] + 1 < Threshold)
    /\ (ReapClass(s) \/ KeepClass(s)) /\ Probe
    /\ ~(KeepClass(s) /\ ~ProbeKept)
    /\ ~(SkipDecided /\ KeepClass(s) /\ surfaced[s])

Process(s) ==
    /\ phase = "run" /\ s \in todo
    /\ Done(s)
    /\ UNCHANGED <<auth, vis, hist, viewing, phase, snap, del, env, doneDel, eff, conv>>
    /\ recent' = IF ~(Rotate /\ ProbeTurn(s) /\ budget > 0) THEN recent
                 ELSE IF s \in recent THEN recent \ {s}             \* it yielded its turn
                 ELSE IF Verdict(s) \in {"live", "indeterminate"}
                      THEN recent \cup {s}                          \* probed: back of the queue
                      ELSE recent
    /\ IF ~mir[s] THEN
            IF Adoptable(s) /\ s \in snap                   \* lost create: adopt
              THEN /\ mir' = [mir EXCEPT ![s] = TRUE] /\ fresh' = [fresh EXCEPT ![s] = TRUE]
                   /\ miss' = [miss EXCEPT ![s] = 0]
                   /\ UNCHANGED <<tomb, surfaced, budget, reaped>>
              ELSE UNCHANGED <<mir, fresh, tomb, surfaced, miss, budget, reaped>>  \* removed meanwhile
       ELSE IF TombCommit /\ Tombstone /\ tomb[s] THEN       \* hard-clean: a tombstone is a
            /\ Remove(s)                                     \* definitive "gone" (TombNeverLive):
            /\ UNCHANGED <<fresh, tomb, surfaced, budget>>   \* no hint, threshold or probe
       ELSE IF s \in snap THEN                              \* hinted: present
            /\ miss' = [miss EXCEPT ![s] = 0]
            /\ UNCHANGED <<mir, fresh, tomb, surfaced, budget, reaped>>
       ELSE IF miss[s] + 1 < Threshold THEN                 \* first misses
            /\ miss' = [miss EXCEPT ![s] = miss[s] + 1]
            /\ UNCHANGED <<mir, fresh, tomb, surfaced, budget, reaped>>
       ELSE IF ~ReapClass(s) /\ ~KeepClass(s) THEN          \* inside the grace
            /\ Park(s)
            /\ UNCHANGED <<mir, fresh, tomb, surfaced, budget, reaped>>
       ELSE IF ~Probe THEN                                  \* the hint alone decides
            IF ReapClass(s) /\ ApplyRemoves
              THEN /\ Remove(s) /\ UNCHANGED <<fresh, tomb, surfaced, budget>>
              ELSE /\ Park(s) /\ UNCHANGED <<mir, fresh, tomb, surfaced, budget, reaped>>
       ELSE IF KeepClass(s) /\ ~ProbeKept THEN                  \* surfaced on the hint alone (~S5)
            /\ Park(s)
            /\ surfaced' = [surfaced EXCEPT ![s] = SurfaceKept]
            /\ UNCHANGED <<mir, fresh, tomb, budget, reaped>>
       ELSE IF SkipDecided /\ KeepClass(s) /\ surfaced[s] THEN   \* decided: never re-probed (F1)
            /\ Park(s)
            /\ UNCHANGED <<mir, fresh, tomb, surfaced, budget, reaped>>
       ELSE IF Rotate /\ s \in recent /\ budget > 0 THEN      \* rotation: yield to the others (F2)
            /\ Park(s)
            /\ UNCHANGED <<mir, fresh, tomb, surfaced, budget, reaped>>
       ELSE IF budget = 0 THEN                              \* budget spent: next pass
            /\ Park(s)
            /\ UNCHANGED <<mir, fresh, tomb, surfaced, budget, reaped>>
       ELSE IF Verdict(s) = "live" THEN                     \* vetoed live
            /\ budget' = budget - 1 /\ miss' = [miss EXCEPT ![s] = 0]
            /\ UNCHANGED <<mir, fresh, tomb, surfaced, reaped>>
       ELSE IF Verdict(s) = "indeterminate" THEN            \* deferred
            /\ budget' = budget - 1 /\ Park(s)
            /\ UNCHANGED <<mir, fresh, tomb, surfaced, reaped>>
       ELSE IF ReapClass(s) /\ ApplyRemoves THEN            \* definitive gone: removed;
            /\ budget' = budget - 1 /\ Remove(s)               \* ID1: the removal tombstones
            /\ tomb' = [tomb EXCEPT ![s] = tomb[s] \/ (Tombstone /\ ReapTombstones)]
            /\ UNCHANGED <<fresh, surfaced>>
       ELSE IF ReapClass(s) THEN                            \* add-only: confirmed, never removed
            /\ budget' = budget - 1 /\ Park(s)
            /\ UNCHANGED <<mir, fresh, tomb, surfaced, reaped>>
       ELSE                                                 \* Keep class: kept for the operator
            /\ budget' = budget - 1 /\ Park(s)
            /\ surfaced' = [surfaced EXCEPT ![s] = SurfaceKept]
            /\ UNCHANGED <<mir, fresh, tomb, reaped>>

\* TwoLevel: the loop knows the applied set changed and restarts / disposes.
ApplyRestart ==
    /\ TwoLevel /\ HonorRestart /\ eff # mir
    /\ eff' = mir
    /\ UNCHANGED <<auth, vis, mir, hist, fresh, tomb, surfaced, miss, viewing, phase, snap, todo, budget, del, env, reaped, doneDel, conv, recent>>

EndPass ==
    /\ phase = "run" /\ todo = {}
    /\ phase' = "idle" /\ snap' = {} /\ budget' = 0
    /\ conv' = (TwoLevel /\ (\A s \in S : mir[s] = Live(s))
                         /\ (HonorRestart => eff = mir))
    /\ UNCHANGED <<auth, vis, mir, hist, fresh, tomb, surfaced, miss, viewing, todo, del, env, reaped, doneDel, eff, recent>>

Reconcile == StartPass \/ EndPass \/ ApplyRestart \/ \E s \in S : Process(s)

Env ==
    \/ AuthReset \/ Trigger \/ Reload
    \/ \E s \in S :
         \/ AuthCreate(s) \/ AuthCreateMirrored(s) \/ AuthDelete(s) \/ HintFlap(s)
         \/ LateWrite(s) \/ ArbitraryWrite(s)
         \/ DeleteRequest(s) \/ DeleteEffectsPartial(s) \/ DeleteEffectsFault(s)
         \/ OperatorPurge(s)

Next == Env \/ Reconcile \/ \E s \in S : GraceLapse(s) \/ DeleteEffects(s)

\* WF on the reconciler (vacuous under ~Background when the trigger is
\* closed: Trigger carries NO fairness), on the clock, on the delete tail and
\* on the restart the loop owes (vacuous unless TwoLevel /\ HonorRestart).
Fairness ==
    /\ WF_vars(StartPass) /\ WF_vars(EndPass) /\ WF_vars(ApplyRestart)
    /\ \A s \in S : WF_vars(Process(s)) /\ WF_vars(GraceLapse(s)) /\ WF_vars(DeleteEffects(s))

Spec == Init /\ [][Next]_vars /\ Fairness

(* ------------------------- generic properties ------------------------- *)
\* SAFETY: the reconciler never removes the mirror of a live key.
NoLiveReap == \A s \in reaped : ~Live(s)

\* SAFETY: a tombstoned key is never live (keys are never reused, and a
\* tombstone lands only after the authority is gone) — what lets a
\* TombCommit pass hard-clean a tombstoned mirror without a probe.
TombNeverLive == \A s \in S : tomb[s] => ~Live(s)

\* SAFETY (ID1): every key the reconciler removed on its own probe verdict
\* carries a durable tombstone, so a confirmed death is never a silently
\* missing mirror. The list-only protocol (~Probe) is excluded: it is a
\* different, unsafe protocol with its own NEG.
ReapedTombstoned == Probe => \A s \in reaped : tomb[s]

\* LIVENESS: no mirror entry outlives its source of truth (Keep class aside).
Ghost(s) == mir[s] /\ ~Live(s) /\ ~KeepClass(s)
EventuallyConverges == <>[](\A s \in S : ~Ghost(s))
ConvergesOn(K) == <>[](\A s \in K : ~Ghost(s))

\* LIVENESS: the counted view is eventually only real or surfaced entries.
\* (surfaced is only ever set to SurfaceKept, so this is the pre-S5
\* Counted(s) => Live(s) \/ surfaced[s], restated on the quota count.)
QuotaCountsOnlyReal == <>[](\A s \in S : QuotaCounted(s) => Live(s))

\* SAFETY (S5): a live key is never surfaced, so it is never dropped from
\* the quota count or offered to the purge (keys are never reused and
\* "gone" is terminal).
NoLiveOrphaned == \A s \in S : surfaced[s] => ~Live(s)

\* LIVENESS: a delete reported DONE never leaves a counted mirror behind.
DeleteTombstones == <>[](\A s \in doneDel : ~Counted(s))

\* LIVENESS (Adopt planes): every live, hinted key is eventually mirrored
\* (and, TwoLevel, loaded).
MirrorCompleteOn(K) == <>[](\A s \in K : Live(s) /\ vis[s] => mir[s] /\ (TwoLevel => eff[s]))

\* SAFETY (TwoLevel): a converged report never coexists with a removed entry
\* still loaded in the running process.
ReportedImpliesEffectClean == conv => \A s \in S : ~Live(s) => ~eff[s]

\* LIVENESS (TwoLevel): a removed entry eventually leaves file AND process.
EffectEventuallyClean == <>[](\A s \in S : ~Live(s) => ~mir[s] /\ ~eff[s])

StateConstraint == env <= MaxEnv

=============================================================================
