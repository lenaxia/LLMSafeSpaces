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
 *   writers      MessageEvent (the event-driven row-creating upserts:
 *                RecordMessage drain, usagestream context-used, count
 *                rebuild — they may arrive LATE, after the delete);
 *                ArbitraryMint (Register on an arbitrary id: PUT
 *                /sessions/:id/seen, PUT /title, the board sweep, the
 *                pod register endpoint — including NON-harness ids:
 *                Foreign).
 *   deleters     DeleteRequest + DeleteEffects (the user REST DELETE,
 *                the agent delete_session / session_delete_bulk through
 *                /internal/v1/session-delete: HardDeleteSession = harness
 *                delete, then the effects tail), with partial failure
 *                (DeleteEffectsPartial: a writer raced the tombstone's
 *                commit) and, S4, a tail fault reported FAILED
 *                (DeleteEffectsFault);
 *                OperatorPurge (the kept-for-operator purge).
 *   reconciler   StartPass (list snapshot), Process (S4 hard-clean of a
 *                tombstoned row, miss counter, guard, by-ID probe with a
 *                per-pass budget, reap / keep / defer), EndPass.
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
 *                    the operator (FALSE = metric + Warn only).
 *
 * GENERALISED (tsk-glassy-snorkel-rockets): the protocol now lives in
 * AntiEntropy.tla, the parameterised reconcile model every state plane
 * instantiates. This module is the SESSION IDENTITY plane's instance: the
 * same constants, variables, configs, properties and counterexample
 * regressions as before, with the plane shape fixed below. The generic
 * action names map 1:1 onto the ones above: HarnessCreate = AuthCreate,
 * CreateNew = AuthCreateMirrored, HarnessDelete = AuthDelete, StoreReset =
 * AuthReset, ToggleVis = HintFlap, MessageEvent = LateWrite, ArbitraryMint
 * = ArbitraryWrite, SidebarView = Trigger, "harnessDone" = "authDone"; the
 * rest keep their names. The S4 durable tombstone (#2706: the tombstone is
 * the delete's single commit point, the pass hard-cleans tombstoned rows)
 * is the TombCommit plane shape. TLC explores exactly the pre-generalisation
 * state space (369,044 distinct).
 *
 *   SkipDecided      (new knob, TRUE in MC) a decided row (surfaced and
 *                    kept) never spends the probe budget again; FALSE is
 *                    TLC modeling finding F1 (NEG_DecidedReprobed).
 ***************************************************************************)
EXTENDS Naturals, FiniteSets

CONSTANTS
    S,                \* session ids (model values)
    Foreign,          \* ids that are not harness-shaped (pi-format 32-hex rows)
    Threshold,        \* reconcileMissThreshold (2)
    ProbeBudget,      \* by-ID probes per pass (the bounded pass)
    MaxEnv,           \* bound on environment events (creates, deletes, writes, faults)
    Probe, ProbeDefinitive, Background, Tombstone, ForeignDeleteOK, SurfaceKept,
    SkipDecided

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
    del,       \* delete in flight: "none" | "authDone" (harness leg done; "harnessDone")
    env,       \* environment events spent
    reaped,    \* history: ids the reconciler reaped
    doneDel,   \* history: ids whose delete was reported DONE to the caller
    eff,       \* unused by this plane (TwoLevel = FALSE): constant FALSE
    conv,      \* unused by this plane (TwoLevel = FALSE): constant FALSE
    recent     \* unused by this instance (Rotate = FALSE): constant {}

\* The session identity plane's shape: the harness is the source of truth,
\* the index row is the mirror; no effect level; the harness can delete on
\* its own; late event upserts carry history (the Keep class); Register
\* mints for any id; the pass scans tombstoned rows and only reaps (lost-
\* create adoption, story S10, is the Adopt arm, off in this instance).
\* Rotate is off to keep the PR #2610 state space: rotation here comes from
\* the miss threshold of 2 (a vetoed row is not re-probed on the next pass);
\* the planes with Threshold 1 need it explicitly (finding F2). TombCommit
\* is S4 (#2706): TombstoneSessionTree writes the tombstone and removes the
\* rows in one statement; a tail that did not commit returns its error.
AE == INSTANCE AntiEntropy WITH
    auth <- h, mir <- row,
    ScanTombstoned <- TRUE, ApplyRemoves <- TRUE, HintFromAuthority <- TRUE,
    HonorRestart <- TRUE, Rotate <- FALSE, Adopt <- FALSE, TwoLevel <- FALSE,
    GoneNeedsTomb <- FALSE, ExternalAuthDelete <- TRUE,
    LateWriters <- TRUE, HistWriters <- TRUE, ArbitraryWriters <- TRUE,
    TombCommit <- TRUE

Spec            == AE!Spec
StateConstraint == AE!StateConstraint
TypeOK          == AE!TypeOK

(* ----------------------------- properties ----------------------------- *)
\* SAFETY: the reconciler never deletes the index row of a live session.
NoLiveReap          == AE!NoLiveReap
\* SAFETY: a tombstoned id is never a live session (what lets the pass
\* hard-clean a tombstoned row without a probe).
TombNeverLive       == AE!TombNeverLive
\* LIVENESS: no ghost survives (every row is live, or a history-bearing
\* un-tombstoned row: the operator's call).
EventuallyConverges == AE!EventuallyConverges
\* LIVENESS: the quota (deleted_at IS NULL) eventually counts only live or
\* surfaced rows.
QuotaCountsOnlyReal == AE!QuotaCountsOnlyReal
\* LIVENESS: a delete reported DONE never leaves a counted row behind.
DeleteTombstones    == AE!DeleteTombstones

=============================================================================
