# Consolidating the 20 platform↔harness mirrors: four state planes, one anti-entropy framework

Story `tsk-glassy-snorkel-rockets`, 2026-12-28. Input: `01-root-cause.md` (§3 is the 20-row inventory), `inventory-A.md` (A-Gn) and `inventory-B.md` (B-Gn). Code read at `origin/main` `a1f39839a`; the PR #2610 model at `4b19c9f9b`.
The production code was read and not modified. The only repo change is the TLA+ work (§3), opened as one PR together with this document as its worklog.

---

## 0. The answer to "why are there 20, and can we consolidate?"

**Why 20.** Each feature that needed to know something about a session, a workspace or a config entry kept its own copy. Each copy got its own writers and its own sync, or no sync at all. Twelve of the 20 rows have no anti-entropy. The other eight each have a bespoke loop, and every one of those loops lacks at least one of five defenses:

| Defense | Missing in today's loops (examples) |
|---|---|
| a by-key **probe with a definitive verdict** before removing anything | #1340 reconcile on non-`ses` ids (H1); `board_death` (A-G4); inbox snapshot union (B-G12) |
| a **durable tombstone** that every writer consults | `session_index` (N1); `session_origins`; claims; subscriptions |
| a **background tick** that does not depend on a viewer | #1340 (sidebar-only, H4); DB↔CR (none); permission config (boot-only) |
| **budgeted, rotating probing** that never re-probes decided rows | #1340 (F1) |
| **removal and effect-awareness**, not just add and file-level | `secretsreconcile` (`restartRequired` dropped; adds-only credential stager) |

**Can we consolidate? Yes.** There are not 20 problems. There are four sources of truth, and every mirror derives from one of them:

| Plane | Source of truth | Mirrors today | After consolidation |
|---|---|---|---|
| **Session identity** | the harness session (existence, parent) plus the user's own fields (title, archived) | rows 1, 2, 3, 9, 10, 11, 13, 15, parts of 20 | ONE session registry row per session ever seen (live or tombstoned), ONE writer API, ONE reconciler |
| **Config delivery** | the per-workspace desired state in Postgres | rows 5, 6 (store part), 14, 18 | ONE typed manifest per workspace, ONE agentd apply-and-converge loop |
| **Workspace lifecycle** | the Workspace CR | rows 7, 8, 19, 6 (IRSA part), parts of 20 | the CR; the DB row and the pod are reconciled mirrors; caches are hints only |
| **Session runtime** | session liveness, read from the registry | rows 4, 12, 16, 17, parts of 20 | ONE session-lifecycle event stream as the fast path, ONE generic orphan reaper as the guarantee |

All four planes run the **same** reconcile protocol (§2). It is the #1340 protocol with its five defenses fixed, which TLC already verified for the identity plane in PR #2610. §3 generalises that model into one parameterised module, `AntiEntropy.tla`. Each plane is an instance of it, and each plane has its own invariants and must-fail counterexamples. The identity instance explores **exactly** the 368,784 states that PR #2610's model explores.

This document changes the orchestrator's grouping in four places (§1.2): row 13 moves to identity, row 6 is split, row 20 is split, and the planes are layered rather than peers.

---

## 1. (a) Mapping all 20 mirrors

### 1.1 Per-row mapping

"SoT" is the single source of truth after consolidation. "Collapses into" lists the writers that stop writing their own copy and call the plane's API instead. "Deleted" lists what goes away outright.

| # | Mirror (01 §3) | Plane | SoT after consolidation | Writers that collapse into the plane API | Deleted outright |
|---|---|---|---|---|---|
| 1 | `session_index` top-level rows ↔ harness sessions | Identity | Harness existence, mirrored by the **registry row** (live or tombstoned) | All 13 row-creating writers. Creators (`POST /sessions/new` `workspace_service.go:1901`, board spawner `board_spawner.go:503`, agentd at-mint `POST /internal/v1/session-register`, routine `indexPreservedSession` `engine.go:1416`) call `Registry.Create` (existence-checked). Observers (`MarkSessionSeen` `:2170`, `RenameSession` `:2248`, `proxy_busy_snapshot.go:403`, `proxy_usagestream.go:421,547`, `proxy_lifecycle.go:526`, `proxy_adapter_crosscutting.go:190`, and the `execWithMintedPhrase` legs `UpsertSessionMessage`/`Title`/`ContextUsed`/`Parent`) call `Registry.Observe`, which is update-only and tombstone-gated | The read-path twin `reapSessionIfGone` (`proxy_session_index.go:218`) becomes an on-demand pass. The board #2470 gap sweep's **re-mint** (`session_index_sweep.go:127`) is deleted: a claim on an unknown session is runtime-plane drift, not an identity create |
| 2 | Top-level quota count | Identity | A **query** over the registry: `state='live' AND origin='user' AND parent IS NULL`, with workers and routines under their own caps (S8) | `CountTopLevelSessions` (`database.go:1167`), `ListWorkerSessions` (`store.go:1381`) and `WorkspaceFleetCount` (`pause.go:492`, display only) become three filters on one table | The quota stops being a mirror at all. The strip's claims-versus-sessions disagreement (A-G14) goes away because both counts read the same rows |
| 3 | Durable tombstone ↔ deleted sessions | Identity | Registry row `state='deleted'`, never hard-deleted inside the retention window | `PropagateSessionDeleted` (`proxy_handlers.go:844`), the #1340 reap (`:415`) and `OperatorPurge` all become `Registry.Delete`/`Registry.Reap`, which are state transitions | The wsstate 30-min session tombstone (`wsstate/redis.go:37`) is deleted as a source of truth; it may stay as a read cache. `DeleteSessionTree`'s hard delete becomes a tombstone transition, and a retention GC hard-purges rows older than the lateness bound |
| 9 | `session_origins` ↔ sessions | Identity | Registry columns `origin` (`user`/`worker`/`routine`/`workflow`) and `disposition` (`keep`/`carrier`), written by `Registry.Create` | Spawner `board_spawner.go:520`, routine `engine.go:1387/1360/698/1655` | **The `session_origins` table** (and `/session-origins`, which becomes a registry filter). Carrier marks become a column update, so there is no separate mark that can be orphaned (A-G6) or lost (A-G7) |
| 10 | Short ids / phrase ledger / register LRU | Identity | Registry column `short_id`. The tombstoned row keeps its phrase, so identity stays stable without a second table | `EnsureSessionRegistered` + `execWithMintedPhrase` become the one `Create` path | **`session_phrase_ledger`** (its only job, remembering the phrase of a hard-deleted row, disappears once rows are not hard-deleted). **The register LRU's short-circuit** (`service.go:186`, the false success A-G5) goes; the LRU stays only as a read cache invalidated on `session.deleted` |
| 11 | Kept-for-operator rows | Identity | Registry `state='orphaned'`: confirmed gone, has history, surfaced, purgeable (S5) | The #1340 `kept_for_operator` outcome becomes a state transition | The log-only outcome (a metric plus a Warn) |
| 13 | Trigger fire sessions / routine carriers | **Identity** (moved from runtime) | The registry row with `origin='routine'` and `fire_id`. `Registry.Create` is idempotent on `fire_id` | Engine `recordRoutineSessionArtifacts`, `propagateCarrierDelete`, `DeleteSessionAuthorized`; agentd `createOpencodeSession` (`workflow_execute.go:598`) registers with `fire_id` | The separate carrier-mark lifecycle (mark → effects → clean). Preserved-routine retention becomes an identity-plane cap (S8) |
| 15 | Session title | Identity | Field ownership on the registry row: `user_title` (user only) and `harness_title` (harness only); display = `coalesce(user_title, harness_title)` | `RenameSession` writes `user_title`; the `SESSION_UPDATED` bridge (`consumer.go:1023`) writes `harness_title` | The last-writer-wins overwrite (`database.go:1363`) |
| 20a | archived marker | Identity | Registry column. A tombstoned row keeps it, so reap followed by re-adopt restores it (B-G17) | `workspace_service.go:2190` | — |
| 20b | `context_used` | Identity | Registry column, display only | usagestream, CRD backfill | **Accepted, no story** (01 §5: display-only, not quota-bearing) |
| 5 | MCP bindings ↔ rendered config ↔ running opencode | Config | The typed manifest entries `kind=mcp` | MCP handlers (`mcp_servers.go` create/update/delete/bind/unbind/auto-apply) and `SeedWorkspaceMCPServers` all call `configplane.Changed(ws)`. The auto bindings become **derived** from the rules at manifest build, not stored, so a deleted rule leaves no orphan binding (B-G7) and no binding is lost at seed time (B-G9) | Only `Bind` notifies today (B-G6); after this, one notify path serves every writer. The per-writer notify calls and the stored `auto` bindings both go |
| 6a | Credentials ↔ harness credential store | Config | Under **relay-only**, the manifest entries `kind=credential` are scoped, expiring relay tokens. Revocation is enforced at the router (design 0058) | Credential bindings, `PushCredentials`, `writeStagedProvidersToAuthStoreW` | The raw-key staging path, which `tsk-claret-octave-upholds` removes. Dead-entry removal is P3 hygiene (§4.3) |
| 6b | IRSA SA annotation | **Lifecycle** (moved) | The Workspace CR spec plus the instance config, rendered by the controller | `ensureWorkspaceServiceAccount` (`controller/.../secrets.go:119-151`) becomes create-or-update on every reconcile | The early return when the SA exists (B-G10) |
| 14 | Permission / allowed-dirs / admin prompt / roles ↔ `agent-config.json` | Config | Manifest entries `kind=allow_dir`, `kind=prompt`, `kind=role` | The bootstrap writer and the resync (`resync_secrets.go:247`, which discards them today) | The boot-only side files as a separate channel: they become manifest entries delivered by the same loop |
| 18 | `pending_refresh` banner | Config | **Derived**: `loaded_rev < applied_rev` for an entry whose restart class is `reload` and that the loop has not yet disposed | `MarkCredentialChanged` (`secrets.go:352`, `user_provider_credentials.go:329/369/413`) | **The independently written flag** (`workspace_agent_state.pending_refresh`). It is computed from agentd's applied-state report, so it cannot be missing for MCP, allowed-dirs or prompt changes |
| 7 | Workspace CR ↔ pod | Lifecycle | The CR's desired phase | The controller (unchanged owner). `handleSuspended` re-checks the pod | — |
| 8 | Workspace DB row ↔ CR | Lifecycle | The CR's existence. The DB row is a reconciled mirror | `CreateWorkspace` (create protocol §2.6), the fire-and-forget `markDeleted` (`workspace_service.go:234`), which becomes a retried transition plus a sweep | The fire-and-forget goroutine as the only deleter |
| 19 | Watcher `knownPhases` ↔ CR | Lifecycle | The CR. `knownPhases` is a **hint** (cache) with a periodic re-list | `Watcher` (`watcher.go`) | Its use as an authority: the state reconciler and the activeSess heal stop iterating it as "the set of workspaces" (S18) |
| 20c | Outbox keys | Lifecycle | Consumer of `workspace.deleted` / terminal phase | `outbox/cleanup.go` | The dependency on observing the transition (B-G15) |
| 20d | Activity annotation | Lifecycle | The CR annotation. The in-memory map is a write buffer | `activity/tracker.go` | Marking a flush done before the patch succeeds (B-G16) |
| 4 | Board claims ↔ harness sessions | Runtime | Registry liveness (`state='live'`). Death is proven by the tombstone | Spawner (create); the claim writers; **new**: the `session.deleted` consumer | The #2470 gap-sweep re-mint (see row 1). `board_death`'s "absent = UNKNOWN" (A-G4) becomes a tombstone read |
| 12 | `board_subscriptions` ↔ subscriber sessions | Runtime | Registry liveness | `SubscribeEntity` (tombstone-gated); `session.deleted` consumer drops edges | Dropping edges only on a delivery attempt (A-G10); treating a transient resolve error as death (A-G15) |
| 16 | Inbox / ask-notify ↔ harness asks | Runtime | The harness's pending asks (by-id), with session liveness | Ask projection; `INPUT_RESOLVED` bridge | **The snapshot union's re-record** (`proxy_inbox.go:155-189`): the hint comes from the authority only |
| 17 | `activeSess` (busy) ↔ harness status | Runtime | Harness status (statusz), with `session.turn_ended` as the fast path | `CheckAndAddActiveSession`, turn end | Iterating `knownPhases` as the heal scope |
| 20e | `session_alerts` | Runtime | — | — | **Accepted, no story** (01 §5: heal-on-read within 1 h) |

All 20 rows are mapped (row 6 and row 20 split across planes). Each row has one SoT. Nine mirrors are deleted outright: `session_origins`, `session_phrase_ledger`, the register-LRU short-circuit, the wsstate tombstone as truth, the board gap-sweep re-mint, the read-path reap twin, the stored `auto` MCP bindings, the `pending_refresh` flag as an independent write, and the inbox snapshot re-record. `knownPhases` is demoted from authority to cache.

### 1.2 Where this departs from the orchestrator's grouping, and why

1. **Row 13 (routine carriers) moves to identity.** Its failures are about who creates a session and how it is classified: the transport-failure orphan has no origin mark (A-G12), preserved sessions count as user sessions (A-G2), and the carrier mark is a separate record that can be orphaned. All three are fixed by `Registry.Create(origin, fire_id)` being idempotent and the origin being a column. No liveness consumer is involved.
2. **Row 6 splits.** The credential-store entries are config-plane desired state, applied by agentd. The IRSA annotation is a Kubernetes object the controller owns. It belongs to the lifecycle plane's standard create-or-update of owned objects, not to agentd's loop.
3. **Row 20 splits** five ways. Two items are accepted with no story, as 01 §5 decided: `session_alerts` and `context_used`.
4. **The planes are layered, not peers.** The runtime plane's source of truth is the identity plane's registry. That is why the identity plane comes first (§4), and why the runtime model assumes every death reaches it as a registry tombstone (`ExternalAuthDelete = FALSE` in `AE_SessionRuntime`, §3). The identity reconciler is the component that converts harness-side deaths into tombstones.
5. **Is a fifth plane needed? No.** I checked each row for a source of truth outside these four. The candidates were the CRD `status.sessions` (it feeds `context_used`, display only) and Redis `wsstate` (every use is a cache or a hint of one of the four). Neither is a source of truth.

---

## 2. (b) The generic anti-entropy framework: `pkg/antientropy`

The package lives in `pkg/` so that both the API (identity, lifecycle, runtime) and agentd (config) import it. It is **extracted from the identity reconciler after S1–S5 land, not written first** (§4.1). The extraction lifts code that is already tested instead of rewriting it, and the existing identity tests become the package's first conformance suite.

### 2.1 Types

```go
package antientropy

// Verdict is the probe contract's only output.
type Verdict uint8
const (
    Live          Verdict = iota // the authority holds the key
    Gone                         // DEFINITIVELY absent (see Contract below)
    Indeterminate                // anything else; never removes, never adopts
)

type ProbeResult struct {
    Verdict Verdict
    Reason  string // bounded label: "tagged_404", "id_grammar", "tombstone", "transport", "5xx", "untyped_4xx", ...
}

// Authority is a plane's source of truth.
type Authority[K comparable] interface {
    // Hint: a cheap, possibly incomplete listing (harness LIST, manifest batch,
    // informer cache). complete=false means "do not even count misses this pass".
    // A hint is NEVER sufficient to remove or exclude anything.
    Hint(ctx context.Context, scope Scope) (keys map[K]HintAttrs, complete bool, err error)
    // Probe: by-key, definitive-or-indeterminate. Must satisfy Contract.
    Probe(ctx context.Context, scope Scope, k K) ProbeResult
}

// Mirror is the derived copy the platform keeps.
type Mirror[K comparable] interface {
    // Scan returns every entry including tombstoned entries whose effect
    // lingers (the TLA+ ScanTombstoned defense), with the guard inputs.
    Scan(ctx context.Context, scope Scope) ([]Entry[K], error)
    Remove(ctx context.Context, scope Scope, k K, why Outcome) error // idempotent
}
type Adopter[K comparable] interface { // optional: lost-create repair / apply
    Adopt(ctx context.Context, scope Scope, k K, attrs HintAttrs) error // must pass the WriterGate
}
type Effector interface { // optional: two-level planes (config)
    Loaded(ctx context.Context, scope Scope) (rev uint64, err error)
    RestartRequired(applied ApplyReport) bool
    Restart(ctx context.Context, scope Scope) error // dispose/reload; the plane decides "when idle"
}

// Guard classifies an entry that is past the miss threshold.
type Guard[K comparable] func(e Entry[K], now time.Time) Class // Reap | Keep | Wait(grace)

// Tombstones are durable death records with a stated retention >= the
// plane's lateness bound. WriterGate is what every mirror writer calls.
type Tombstones[K comparable] interface {
    Tombstoned(ctx context.Context, scope Scope, k K) (bool, error)
}
type WriterGate[K comparable] struct{ T Tombstones[K] }
func (g WriterGate[K]) Admit(ctx context.Context, scope Scope, k K) error // ErrTombstoned | nil | err (fail CLOSED)

// Progress is persisted per (plane, scope, key) so passes resume.
type Progress struct {
    Misses        int
    Deferrals     int
    LastProbedAt  time.Time
    DecidedAt     time.Time // Keep+surfaced, or parked: excluded from the budget until the entry changes
    ParkedUntil   time.Time // after MaxDeferrals: exponential re-probe, alert fires
}
type ProgressStore interface { /* Load(scope) map[K]Progress; Save(scope, map[K]Progress) */ }

type Policy struct {
    MissThreshold    int           // consecutive complete-hint misses before probing (identity: 2)
    Grace            time.Duration // Guard's Wait window (identity: 15m)
    ProbeBudget      int           // probes per pass
    ProbeConcurrency int           // bounded parallel probes (identity: 8)
    PassDeadline     time.Duration // background pass
    OnDemandDeadline time.Duration // PassNow (quota gate: <= 2s)
    MaxDeferrals     int           // then Parked + alert
    Tick             time.Duration // background cadence per scope
    ClaimTTL         time.Duration // cross-replica scope claim
}

type Plane[K comparable] struct {
    Name      string // metric label: identity | config | lifecycle | runtime.<consumer>
    Authority Authority[K]
    Mirror    Mirror[K]
    Adopter   Adopter[K]  // nil = never adopts
    Effector  Effector    // nil = one level
    Guard     Guard[K]
    Tomb      Tombstones[K]
    Progress  ProgressStore
    Policy    Policy
    Scopes    func(ctx context.Context) ([]Scope, error) // e.g. Active workspaces; NOT the watcher cache
}

type Runner struct { /* planes, a cross-replica claimer (the #1340 wsstate claim, generalised), metrics */ }
func (r *Runner) Run(ctx context.Context)                                        // background tick for every plane x scope
func (r *Runner) PassNow(ctx context.Context, plane string, s Scope, why Trigger) (Report, error) // bounded, on demand
```

### 2.2 The pass (one algorithm, every plane)

```
pass(plane, scope, deadline):
  hint, complete := Authority.Hint()        // a hint error or !complete => misses are not counted this pass
  entries := Mirror.Scan()                   // includes tombstoned entries whose mirror lingers
  progress := Progress.Load()
  candidates := []
  for e in entries:
      if e.key in hint:                   progress[e].Misses = 0; continue
      if !complete:                       continue
      progress[e].Misses++
      if progress[e].Misses < MissThreshold: continue
      switch Guard(e):
        Wait:  continue                                     // inside the grace
        Keep where DecidedAt set and entry unchanged: continue   // F1: decided rows never spend budget
        default: candidates += e
  if Adopter != nil:  candidates += {k in hint : k not in entries and WriterGate.Admit(k) == nil}
  order candidates by (never probed first, then oldest LastProbedAt)  // rotation: the tail cannot starve
  probe up to ProbeBudget of them, ProbeConcurrency at a time, before deadline:
      Live          -> Misses = 0 (vetoed_live) | adopt if absent from the mirror
      Indeterminate -> Deferrals++; if Deferrals >= MaxDeferrals: ParkedUntil = now + backoff (alert)
      Gone          -> Reap class: Mirror.Remove (reaped) | Keep class: mark decided + surface (kept)
  Progress.Save()                                        // persisted: the next pass resumes, it does not restart
  if Effector != nil: report applied; if RestartRequired: Restart when the plane allows; report loaded
```

### 2.3 The definitive-verdict contract

A probe returns **`Gone`** only on one of three kinds of evidence:
- **Typed absence from the authority for this key**: the 2.x tagged 404 `SessionNotFoundError`, a Kubernetes `NotFound` on a direct GET, or a manifest entry whose state is `removed`.
- **The key cannot exist**: it is outside the bound authority's id grammar. Example: a non-`^ses` id on opencode, which also covers the 2.5.1 `400 InvalidRequestError` on a session-id parameter (S1).
- **A durable tombstone** for the key, read from the plane's own `Tombstones` or, for the runtime plane, from the registry.

**Everything else is `Indeterminate`**: transport errors, timeouts, 5xx, untyped 4xx, an empty list, absence from a cache, or a missing row with no tombstone. The second and third kinds of evidence are what remove the indeterminate-forever lasso (NEG_ProbeIndeterminateForever). The "everything else" rule is what keeps NEG_ListOnlyReap red.

Each Authority ships a conformance test built from `antientropytest.ProbeContract(t, probe, fixtures)`. The fixtures replay **recorded wire**, for example 01's 2.5.1 recordings (`repro/`), and assert the verdict for every response class. A new harness version must re-record the wire before its probe can return `Gone`.

### 2.4 Durable tombstones

- **Where:**
  - identity: the registry row in `state='deleted'` (S4);
  - config: the manifest entry with `state='removed'`, kept for N revisions;
  - lifecycle: the CR's phase / `deletionTimestamp`, plus the DB row's `deleted_at` (never hard-deleted by the sweep);
  - runtime: reads identity's.
- **Commit point.** A delete reports done only after the tombstone is durable (S4 criterion 2; `DeleteTombstones` in every instance). If the effects tail fails after that, the mirror lingers hidden, and the scan finds it through `ScanTombstoned`.
- **Writers.** Every writer that can create a mirror entry calls `WriterGate.Admit` inside the same statement or transaction. For SQL that is `INSERT … SELECT … WHERE NOT EXISTS (tombstone)`. A gate read error fails closed: no write, and a retryable error.
- **Retention.** A tombstone is kept for at least the plane's **lateness bound**: the longest time a late writer can still arrive. For identity, the board lease plus the event replay window; 30 days is suggested. A GC then hard-purges. The models assume ids are never reused. That is true for opencode `ses_` ids, workspace UUIDs and manifest entry ids, and the design must keep it true.

### 2.5 Triggers

- **The background tick**, per plane and scope, with a cross-replica claim. It never depends on a view: this is the `Background` defense. Scopes come from the authority (for example, Active CRs from a direct list), never from the watcher cache.
- **`PassNow(plane, scope, trigger)`**, bounded by `OnDemandDeadline`, for the gates that refuse a user:
  - identity: `EnforceMaxActiveSessionsOnCreate` runs one pass before it returns 429 at the cap (S2);
  - runtime: the `MaxActiveSessions` busy check runs one `activeSess` pass before it refuses (S18);
  - lifecycle: `maxWorkspacesPerUser` runs one DB↔CR pass before it refuses.

  On-demand passes **fail closed**: if the pass cannot finish within its bound, the gate decides from the unhealed count, as it does today.
- **Events as the fast path.** `session.deleted` and `workspace.deleted` (§2.7) let consumers converge in seconds. The tick is the guarantee. The models encode this split: an event is `DeleteEffects`, a lost event is `DeleteEffectsPartial`, and convergence never depends on events arriving.

### 2.6 Per-plane instantiation

| Framework slot | Identity | Config | Lifecycle | Runtime |
|---|---|---|---|---|
| Scope | workspace | workspace | user (row sweep); workspace (pod) | workspace |
| Authority.Hint | harness `ListSessions` (cursor-exhausted) | the delivered manifest batch | a direct CR List (not the watcher cache) | harness list / statusz / pending asks |
| Authority.Probe | `SessionGetV2` + id grammar + registry tombstone (S1) | the manifest entry's typed state | a direct CR GET | a registry by-id lookup (tombstone = Gone; missing = Indeterminate); asks: by-id pending check |
| Mirror | registry rows (`state in live,orphaned`, plus `deleted` rows with lingering effects) | rendered file plus the credential store entries | DB rows; pods | claims; subscription edges; inbox records; the active set |
| Adopter | **yes** (S10, ID4): register list-visible sessions that have no row, parent taken from the list | **yes**: apply desired entries | **yes**: the controller creates the pod; the sweep derives the DB row for an orphan CR | **no**: runtime entries are never invented |
| Effector | — | **yes**: `Loaded` = opencode's config rev; restart = dispose when no turn is active, else set the derived banner | — | — |
| Guard | `DefaultReapGuard` (count zero past the 15 min grace) ∨ tombstoned ∨ `disposition=carrier`; Keep = history | none (removal is definitive) | none | the claim grace (phantom-reap 5 min); `pending_input` claims: Keep + surface (A-G9) |
| Tombstones | registry `state='deleted'` | manifest `removed` records | CR phase / `deleted_at` | the identity registry |
| Writers through WriterGate | `Create`, `Observe`, adoption | — (the manifest is built, not written) | the create protocol | spawner claim, `SubscribeEntity`, ask projection |
| Events emitted | `session.created`, `session.turn_ended`, `session.deleted` | `config.applied` (status) | `workspace.deleted` | — (it consumes) |

**The lifecycle create protocol** (B-G13): the DB row is inserted first in `state='provisioning'`, then the CR is created, then the row moves to `active`. If the CR create fails, the row is marked `failed`, which is not counted. The sweep handles both orphans:
- a CR with no row is adopted into a row with `state='adopted'`, owned by the CR's owner label;
- a `provisioning` row older than T whose CR GET returns `NotFound` is marked `failed`.

### 2.7 The session-lifecycle event stream (runtime plane fast path)

- **Transport.** The stream reuses `pkg/eventbus` (design 0072: per-workspace Redis Stream, consumer groups, at-least-once, replay of the retained window). It does not invent a new bus.
- **New topics:** `session.{id}.created`, `session.{id}.turn_ended`, `session.{id}.deleted`, `workspace.{id}.deleted`.
- **Producer.** The registry publishes **post-commit** from a transactional outbox row (`session_lifecycle_outbox`, written in the same transaction as the state transition). A crash between commit and publish therefore re-publishes on restart.
- **Consumer groups:** `board` (clear or depose claims, drop subscription edges), `inbox`, `activesess`, `retention`.
- **Why the stream is not the guarantee.** 0072 caps retention with `MAXLEN ~10k`, and a trimmed cursor resumes at the head. Events can be lost, and that is fine, because the reaper converges from the durable tombstone (`NEG_RuntimeDeathUnprovable` shows what happens without one).

### 2.8 Standard metrics and alerts (every plane, label `plane`)

| Metric | Type | Meaning |
|---|---|---|
| `antientropy_pass_total{plane,trigger=tick\|on_demand\|event,result=ok\|deadline\|error}` | counter | passes run |
| `antientropy_outcome_total{plane,outcome}` | counter | `reaped`, `adopted`, `vetoed_live`, `deferred`, `parked`, `kept`, `wait_grace`, `budget_exhausted`, `removed_effect`, `restarted` |
| `antientropy_drift_entries{plane}` | gauge | entries in the mirror with no live authority, plus live authority with no mirror (Adopt planes), as of the last pass |
| `antientropy_deferred_entries{plane}` / `antientropy_parked_entries{plane}` / `antientropy_decided_entries{plane}` | gauge | backlog by state |
| `antientropy_oldest_deferred_age_seconds{plane}` | gauge | rotation health |
| `antientropy_pass_duration_seconds{plane,trigger}` | histogram | budget sizing |
| `antientropy_last_pass_timestamp{plane}` | gauge | trigger health |
| `antientropy_applied_not_loaded_seconds{plane="config"}` | gauge | the two-level lag |

Alerts:
- **`AntiEntropyDeferredGrowingReapedFlat`**: `increase(outcome_total{outcome="deferred"}[1h]) > 0 and increase(outcome_total{outcome=~"reaped|removed_effect"}[1h]) == 0 and deferred_entries > 0`, for 2 h. This alert would have fired on the 74/75 workspace on day one.
- **`AntiEntropyParked`**: `parked_entries > 0` for 1 h (an indeterminate verdict that survived `MaxDeferrals`).
- **`AntiEntropyNoPass`**: `time() - last_pass_timestamp > 3 × tick` for a plane with scopes. This catches H4.
- **`AntiEntropyBudgetExhaustedEveryPass`**: `budget_exhausted` on at least 90% of passes for 30 min. This catches F1 and H2.
- **`AntiEntropyDriftNotShrinking`**: `drift_entries` non-decreasing and above 0 for 6 h.
- **`ConfigAppliedNotLoaded`**: `applied_not_loaded_seconds > 15m`. A removed MCP server or credential is still loaded.

Today's `session_index_reconcile_outcomes_total` (`sessionindex/service.go:72-75`) maps onto `antientropy_outcome_total{plane="identity"}`. The extraction keeps both for one release.

---

## 3. (c) TLA+: one parameterised model, four instances

### 3.1 Why one generalised model, not four separate ones

Per-plane models would duplicate the reconcile pass four times. They would also drift: the F1 fix would have to be rediscovered in every copy. The planes differ only in **shape**:
- whether the reconciler adopts;
- whether there is an effect level;
- whether death needs a tombstone to be provable;
- whether the authority can die outside the delete path;
- which writers exist.

They do **not** differ in protocol. So `spec/tla/AntiEntropy.tla` is PR #2610's protocol with the session-index specifics lifted into seven plane-shape constants, and its defenses kept as twelve knobs (the original six, plus six). Each plane is a module that instances it and adds the plane's named invariants.

| Module | How it instances `AntiEntropy` |
|---|---|
| `SessionIndexReconcile.tla` (identity) | `INSTANCE AntiEntropy WITH auth <- h, mir <- row, …`. Its constants, variables, the `MC_` config, the four PR #2610 NEGs and their pinned properties are all unchanged; each cfg gains one line, `SkipDecided = TRUE`. **TLC explores exactly 368,784 distinct states at depth 28**, the same as the pre-generalisation model. That is the evidence that the generalisation is faithful |
| `AE_ConfigDelivery.tla` | `EXTENDS AntiEntropy`: Adopt, TwoLevel (file vs loaded, `Reload`, `ApplyRestart`, the `conv` report) |
| `AE_WorkspaceLifecycle.tla` | `EXTENDS AntiEntropy`: Adopt, keys split into `Pods` and `Rows` |
| `AE_SessionRuntime.tla` | `EXTENDS AntiEntropy`: GoneNeedsTomb, deaths only via the registry, late writers without history, keys split into `Claims` and `Asks` |

New defense knobs:
- `SkipDecided` (F1);
- `ScanTombstoned` (the pass visits tombstoned entries whose mirror lingers);
- `ApplyRemoves` (not add-only);
- `HintFromAuthority` (the hint is not unioned with the mirror);
- `HonorRestart` (a two-level plane restarts, and reports converged only once the effect matches);
- `Rotate` (a key that was just probed and vetoed live, or deferred, yields its next probe slot: oldest-probed first). This knob was added because of TLC finding F2 (§3.4).

New shape constants: `Adopt`, `TwoLevel`, `GoneNeedsTomb`, `ExternalAuthDelete`, `LateWriters`, `HistWriters`, `ArbitraryWriters`.

### 3.2 Invariants per plane, each with a must-fail NEG

| Plane | Property | Kind | Statement | Must-fail NEG (one defense removed) | Today's code it reproduces |
|---|---|---|---|---|---|
| Identity | `NoLiveReap` | safety | never deletes the row of a live session | `NEG_ListOnlyReap` (`Probe=FALSE`) | pre-#1850 list-only reap |
| Identity | `EventuallyConverges` | liveness | `<>[]` no ghost rows | `NEG_ProbeIndeterminateForever` (`ProbeDefinitive=FALSE`); `NEG_SidebarOnlyTrigger` (`Background=FALSE`); **new** `NEG_DecidedReprobed` (`SkipDecided=FALSE`) | H1 (the 55); H4; F1 |
| Identity | `QuotaCountsOnlyReal` | liveness | `<>[]` the quota counts only live or surfaced rows | covered by the same defenses (01 §4) | — |
| Identity | `DeleteTombstones` | liveness | `<>[]` no done-delete is still counted | `NEG_DeleteWithoutTombstone` (`Tombstone=FALSE`) | N1 resurrection |
| Config | `NoDesiredRemoved` | safety | never removes a still-desired entry | `NEG_ConfigPartialManifestRemoves` (`Probe=FALSE`) | B-G3 zero-provider resync deletes `agent-config.json` |
| Config | `RemovedNeverLive` | safety | a converged report never coexists with a removed entry still loaded in opencode | `NEG_ConfigRestartRequiredDropped` (`HonorRestart=FALSE`) | B-G1: `restartRequired` dropped at `secrets.go:1325`, file-level `spawnedRev` |
| Config | `RemovedEntryEventuallyGone` | liveness | `<>[]` a removed entry is gone from the file, the store and the process | `NEG_ConfigAddOnlyApply` (`ApplyRemoves=FALSE`) | B-G2: `PushCredentials` adds only. **The brief's `RevokedCredentialEventuallyGone`**: renamed, because under relay-only it is hygiene for credentials and security for MCP secrets (§4.3) |
| Config | `RemovedEntryEventuallyGone` (2nd NEG) | liveness | as above | `NEG_ConfigNoRotation` (`Rotate=FALSE`) | F2: a desired entry missing from a partial batch is vetoed live every pass and spends the probe |
| Config | `DesiredEventuallyLoaded` | liveness | `<>[]` a desired entry is loaded | `NEG_ConfigNotifyOnly` (`Background=FALSE`) | delivery that depends on a notify (B-G6) |
| Lifecycle | `NoLiveWorkspaceReaped` | safety | the sweep never deletes the pod or row of a live CR | `NEG_LifecycleCacheMissReaps` (`Probe=FALSE`) | a sweep trusting `knownPhases` (B-G14) |
| Lifecycle | `NoOrphanPod` | liveness | `<>[]` no pod outlives its CR's Active intent | `NEG_SuspendIgnoresPodDelete` (`ScanTombstoned=FALSE`) | B-G4: the pod-delete error is ignored and `handleSuspended` never re-checks |
| Lifecycle | `NoOrphanPod` (2nd NEG) | liveness | as above | `NEG_LifecycleNoRotation` (`Rotate=FALSE`) | F2: a live workspace missing from a stale cache is re-probed every pass and starves the orphan pod |
| Lifecycle | `DBRowMatchesCR` | liveness | `<>[]` no ghost row and no CR without a row | `NEG_FireAndForgetSoftDelete` (`Background=FALSE`) | B-G8 / B-G13: `markDeleted` is fire-and-forget; no DB↔CR loop |
| Runtime | `NoLiveClaimReaped` | safety | the orphan reaper never removes a live session's claim, edge or ask | `NEG_RuntimeListOnlyReap` (`Probe=FALSE`) | reaping on the wsstate ACTIVE set or a list miss alone |
| Runtime | `NoClaimOnDeadSession` | liveness | `<>[]` no claim or edge outlives its session | `NEG_RuntimeDeathUnprovable` (`Tombstone=FALSE`) | A-G4: after a successful delete the row is gone and `board_death.go:58` reads absent as UNKNOWN |
| Runtime | `NoZombieAsk` | liveness | `<>[]` no ask record outlives the harness ask | `NEG_RuntimeSnapshotUnion` (`HintFromAuthority=FALSE`) | B-G12: the snapshot union re-presents missing records |

Every MC config checks `TypeOK` plus all of its plane's properties with every defense on. Every NEG config flips exactly one knob and checks only its pinned property (plus `TypeOK`). Each NEG is pinned in `negatives.tsv`, so the lane is red if it ever passes or fails on a different property.

### 3.3 TLC results

TLC 1.8.0, the vendored jar, one worker, `-coverage 1`. These are the same flags `run-tlc-lane.sh` uses.

| Config | Module | Result | Distinct states |
|---|---|---|---|
| `MC_SessionIndexReconcile` | `SessionIndexReconcile` (identity instance) | **PASS**: `TypeOK`, `NoLiveReap`, `EventuallyConverges`, `QuotaCountsOnlyReal`, `DeleteTombstones` | **368,784**, depth 28. Identical to PR #2610's pre-generalisation model |
| `NEG_ListOnlyReap` / `NEG_ProbeIndeterminateForever` / `NEG_SidebarOnlyTrigger` / `NEG_DeleteWithoutTombstone` | identity | still fail with exactly `NoLiveReap` / `EventuallyConverges` / `EventuallyConverges` / `DeleteTombstones` | IDENTITY_NEG_NOTE |
| `NEG_DecidedReprobed` (new, F1) | identity | fails with exactly `EventuallyConverges` | IDENTITY_NEG_NOTE |
| `MC_AE_ConfigDelivery` | `AE_ConfigDelivery` | **PASS**: `TypeOK`, `NoDesiredRemoved`, `RemovedNeverLive`, `RemovedEntryEventuallyGone`, `DesiredEventuallyLoaded` | 55,094 |
| `NEG_ConfigPartialManifestRemoves` | config | fails `NoDesiredRemoved` (rc 12) | counterexample at 2,040 |
| `NEG_ConfigRestartRequiredDropped` | config | fails `RemovedNeverLive` (rc 12) | at 8,189 |
| `NEG_ConfigAddOnlyApply` | config | fails `RemovedEntryEventuallyGone` (rc 13) | 50,086 |
| `NEG_ConfigNoRotation` | config | fails `RemovedEntryEventuallyGone` (rc 13) | 51,722 |
| `NEG_ConfigNotifyOnly` | config | fails `DesiredEventuallyLoaded` (rc 13) | 21,326 |
| `MC_AE_WorkspaceLifecycle` | `AE_WorkspaceLifecycle` | **PASS**: `TypeOK`, `NoLiveWorkspaceReaped`, `NoOrphanPod`, `DBRowMatchesCR` | 15,730 |
| `NEG_LifecycleCacheMissReaps` | lifecycle | fails `NoLiveWorkspaceReaped` (rc 12) | at 1,291 |
| `NEG_SuspendIgnoresPodDelete` | lifecycle | fails `NoOrphanPod` (rc 13) | 15,790 |
| `NEG_LifecycleNoRotation` | lifecycle | fails `NoOrphanPod` (rc 13) | 14,774 |
| `NEG_FireAndForgetSoftDelete` | lifecycle | fails `DBRowMatchesCR` (rc 13) | 15,730 |
| `MC_AE_SessionRuntime` | `AE_SessionRuntime` | **PASS**: `TypeOK`, `NoLiveClaimReaped`, `NoClaimOnDeadSession`, `NoZombieAsk` | 10,938 |
| `NEG_RuntimeListOnlyReap` | runtime | fails `NoLiveClaimReaped` (rc 12) | at 888 |
| `NEG_RuntimeDeathUnprovable` | runtime | fails `NoClaimOnDeadSession` (rc 13) | 11,462 |
| `NEG_RuntimeSnapshotUnion` | runtime | fails `NoZombieAsk` (rc 13) | 3,664 |

The lane rows are: `models.tsv` `MC_AE_ConfigDelivery 55094 72000 100`, `MC_AE_WorkspaceLifecycle 15730 21000 100` and `MC_AE_SessionRuntime 10938 14500 100` (about 30% headroom each), plus 13 new rows in `negatives.tsv`. `MC_SessionIndexReconcile`'s row is unchanged. The plane models take seconds each, so the lane's wall time grows by under a minute.

### 3.4 Modeling finding F2: a vetoed-live entry starves the budget without rotation

The first run of `MC_AE_ConfigDelivery` and `MC_AE_WorkspaceLifecycle` had every defense on but no rotation, and TLC found a lasso in each. It violated `RemovedEntryEventuallyGone` in the config model and `NoOrphanPod` in the lifecycle model.

The trace has a **live** entry that is missing from the hint: a partial batch, or a stale cache. With a miss threshold of 1, that entry reaches the probe on every pass, is vetoed live, and spends the pass's only probe. The removed entry or orphan pod behind it never gets probed.

This is F1's sibling. F1 is about *decided* rows, which must not spend the budget. F2 is about *vetoed* rows, which must not spend it on every pass either.

- **In production:** today's identity pass resets the miss counter on a live veto (`proxy_session_index.go:386-414`), so with threshold 2 a vetoed row is re-probed on every other pass. That alternation is what hides F2 in the identity instance. It is not a guarantee once several rows are vetoed or deferred.
- **The fix is the framework's ordering rule (§2.2):** probe in oldest-`LastProbedAt` order. The model encodes this as `Rotate`: a key probed in this round yields its next slot.
- **The identity instance keeps `Rotate = FALSE`.** This preserves PR #2610's exact state space as the faithfulness check, so its rotation comes from threshold 2. S3 already builds explicit rotation in production. Re-checking the identity instance with `Rotate = TRUE` is listed in FW1.

### 3.5 What the models do not cover

- **Correlation between mirrors of one entity.** The lifecycle model checks pod↔CR and row↔CR as independent relations, and the runtime model checks claim↔session and ask↔session independently. Each relation is reconciled independently in the design too.
- **Concrete time.** Only grace lapse and fairness are modelled.
- **The Effector's "dispose only when idle" rule.** It is abstracted to a fair `ApplyRestart`. Its precondition is a runtime-plane fact (no active turn), and the design bounds it with the derived banner (§2.6).
- **The event stream's ordering.** Events are the fast path; the models need only that they may be lost (`DeleteEffectsPartial`).
- **The runtime model's `ExternalAuthDelete = FALSE`** is a design obligation, not a theorem. The identity reconciler must tombstone every harness-side death it confirms (story ID1, criterion 3).

---

## 4. (d) Migration order and the disposition of every story in `epc-salted-dune-seizes`

### 4.1 Order

The order follows severity and quota impact, then dependencies. **The rule: instance first, then framework.** The identity plane's in-flight stories land in the existing code. The framework is extracted from that code, and the other planes are built on the extracted package.

| Wave | Work | Why now |
|---|---|---|
| **1 (in flight)** | Identity S1, S2, S3, S4, S5, S8. **Lifecycle LC1** (orphan pod; IRSA converge), in parallel | P1 and quota-blocking: 74/75 on the live workspace; worker and routine counting. LC1 is P1 (an invisible running agent; PVC contention), small, controller-only, and independent |
| **2** | **FW1** extract `pkg/antientropy` from the identity reconciler. **ID1** the single registry writer API. **RT1** the lifecycle event stream | ID1 closes the remaining identity births (N4, N2) and gives runtime its authority. FW1 is the base every later plane builds on |
| **3** | **CF1** typed manifest, **CF2** agentd converge loop (P1: removed MCP servers and their secrets stay live, B-G1). **RT2** board claims | Config is the next P1. RT2 frees the `Workers n/25` quota (P1) |
| **4** | ID2 to ID7, RT3 to RT5, LC2, LC3 | P2 drift and the deletion of redundant mirrors |
| **5** | CF3 dead credential entries (P3), the legacy cleanup in ID7 | Hygiene. CF3 becomes nearly empty once `tsk-claret-octave-upholds` lands |

### 4.2 Disposition of every story in `epc-salted-dune-seizes`

| Story | Short id | State | Disposition | What changes |
|---|---|---|---|---|
| S1 definitive verdict | `tsk-glassy-geyser-reviews` | backlog (running) | **Keep, unchanged** | It is the identity plane's Authority.Probe and the contract's first conformance fixture. FW1 lifts it as is |
| S2 background tick + quota-gate pass | `tsk-ember-nutmeg-covers` | backlog (running) | **Keep, unchanged** | It is the identity plane's tick and `PassNow`. FW1 generalises its claim and cadence without changing behaviour |
| S3 probe rotation (F1) | `tsk-dual-snorkel-covers` | backlog (running) | **Keep, unchanged** | It is the framework's scheduler and its metrics; FW1 lifts them. Its criterion 3 ("MC stays green") still holds: the generalised identity model explores the same 368,784 states |
| S4 durable tombstone | `tsk-upland-spangle-reviews` | backlog (running) | **Keep, unchanged** | It is the identity Tombstones, the WriterGate, and the done-after-durable rule. ID1 and RT2 depend on it. One note, not a change: keeping `deleted_at` rows (S4's first option) is what lets ID7 delete the phrase ledger and keep the archived marker |
| S5 kept-for-operator surfaced | `tsk-wayward-spangle-loses` | backlog (running) | **Keep, unchanged** | It is the identity Guard's Keep class, the `orphaned` state, and the operator surface |
| S8 quota counts what the owner ruled | `tsk-vibrant-sweater-blooms` | in_progress | **Keep, unchanged** | It is the identity plane's quota query by `origin`. ID2 later moves `origin` from `session_origins` onto the registry row; S8's filter keeps its semantics and only its join changes |
| S6 no row minting | `tsk-granite-rudder-refrains` | paused | **Merge into ID1** | ID1 collapses the call sites onto `Create`/`Observe` instead of adding six per-site guards. S6's §1.3 SQL criterion moves to ID1 |
| S7 parent link at birth | `tsk-valued-pagoda-reprints` | paused | **Merge**: the birth half into ID1 (`Create(parent)`); the harness-list parent into ID4 (adoption) | `BackfillSessionParents` (24 h) is deleted in ID4 |
| S9 agent sees the index | `tsk-copper-scroll-recants` | paused | **Re-scope as ID6** | One read path: `session_list` / `session_metadata` read the registry with a harness-liveness column. Delete by phrase or title resolves against the registry |
| S10 lost-create adoption | `tsk-peaceful-marigold-exhales` | paused | **Re-scope as ID4** | It becomes the identity Adopter, tombstone-gated, with the parent taken from the list. Adoption turns ID1's update-only `Observe` on an unknown id into a row within one pass |
| S11 board claims react to death | `tsk-bronze-railroad-cheers` | paused | **Re-scope as RT2** | The `session.deleted` consumer plus the runtime orphan reaper with a registry probe. Retention skips claimed sessions. `pending_input` dead claims use the Keep class plus a notice |
| S12 MCP and permission changes | `tsk-glassy-rodeo-drills` | paused | **Re-scope, split into CF1 + CF2** | CF1: the typed manifest, one notify path, derived auto bindings (B-G5, G6, G7, G9). CF2: the converge loop with removal and restart, which also fixes the zero-provider resync (B-G1, G3, row 18) |
| S13 credential revocation | `tsk-rival-pivot-blooms` | paused | **Delete** | Per the owner note: no raw-key revocation mechanism. Relay-only is the answer (`tsk-inky-finch-masks`, `tsk-claret-octave-upholds`). Its parts move: B-G2 dead entries to **CF3** (P3); B-G10 IRSA to **LC1**; B-G9 seeds to **CF1** (seeds become derivation) |
| S14 CR / pod / DB | `tsk-bronze-lilac-wiggles` | paused | **Re-scope, split into LC1 + LC2 + LC3** | LC1: controller (B-G4, B-G10). LC2: DB↔CR sweep and the create protocol (B-G8, G13). LC3: watcher re-list and `workspace.deleted` consumers (B-G14, G15, G16) |
| S15 subscription and origin hygiene | `tsk-distant-verdict-notices` | paused | **Delete; criteria redistributed** | Origins go to **ID2** (the table is deleted; A-G6, G7). Subscriptions go to **RT3** (A-G10, G15). Workspace-delete purge of registry and ledger goes to **ID7** (A-G13) |
| S16 title, inbox, activity, outbox | `tsk-orient-vocalist-squeals` | paused | **Delete; criteria redistributed** | Title and archived marker go to **ID3**. The inbox goes to **RT4**. The activity flush and outbox orphans go to **LC3** |
| S17 routine transport orphan | `tsk-wooden-cadet-reviews` | paused | **Re-scope as ID5** | Idempotent `Registry.Create(fire_id)` plus the agentd fire record. S17's three criteria are kept |
| S18 phantom busy | `tsk-insular-windmill-weeds` | paused | **Re-scope as RT5** | `activeSess` as the `turn_ended` consumer plus `PassNow` at the gate. The heal scope comes from the authority, not `knownPhases`. S18's three criteria are kept |

Also: this story (`tsk-glassy-snorkel-rockets`) is **TLA1**. Its PR supplies the generalised model that every later story's "keep the model green" criterion refers to.

### 4.3 Credentials and relay-only (owner note, 2026-12-28)

1. **Relay-only is the credential-plane answer.** With relay-only, the harness store holds only scoped, expiring relay tokens, and the router enforces revocation. This design builds **no raw-key revocation mechanism**. S13 is deleted, and the credential half of `RemovedEntryEventuallyGone` is hygiene.
2. **Dead-entry removal stays in the config plane as P3 (CF3).** The manifest carries `removed` records for credential entries. Two places consume them:
   - CF2's converge loop deletes the store entry, including the *last* provider. Today that case makes no stager call at all (`secrets.go:1437`).
   - The boot credential sweep (`boot_credential_sweep.go`) is extended from "empty-key only" to "not desired by the manifest".

   Under relay-only the dead entry is an expired token, so the removal only keeps the provider list honest.
3. **The residual for relay-off installs, stated explicitly.**
   - **Today, verified in code:** a revoked or unbound raw key is **never** deleted. `PushCredentials` iterates only the staged providers (`client.go:198-213`). The boot sweep deletes only credentials with an *empty* key (`boot_credential_sweep.go` header: "delete every stored credential that is a key credential with an empty key"). On 2.x the store is SQLite on the PVC, so the key survives restarts.
   - **With CF3:** the raw key persists on disk until the next converge pass on a running pod (≤ 60 s plus backoff), or until the next boot sweep for a suspended pod. It persists **in opencode's memory** until the next dispose or restart. For first-party providers that need no provider block, it may remain usable for that window.
   - **Should relay-off remain supported for multi-tenant instances? No.** A multi-tenant instance must not put raw provider keys in an agent-writable pod: the pod's agent can read its own store. The owner has already ruled on this ("Neither should be optional. Remove the options.", `tsk-claret-octave-upholds`, which removes `relayOnlyKeyDelivery.enabled` and the raw-key paths). Until that lands, this cluster runs relay-off because of the `rbac.scope=cluster` pin (`tsk-inky-finch-masks`), and the residual above applies. Exposure today is nil (the free-tier `public` key and Bedrock over IRSA, per `tsk-inky-finch-masks`). CF3 is therefore sequenced **after** `tsk-claret-octave-upholds` and shrinks to the relay-token hygiene case.

---

## 5. (e) Sprint-Board-ready stories for the consolidated plan

Common to every story:
- **Source of truth:** this document, `01-root-cause.md` and the inventories.
- **Models:** keep the TLA+ models green and their NEGs red (`spec/tla/AntiEntropy.tla` and its instances). If you change a plane's protocol, change its instance first.
- **Working rules:** one worktree per lane, `/workspace/wt-sae-<key>`, with `GOCACHE=/workspace/.cache/go-build`. Run targeted tests only while other lanes are active. Run heavy tests only when `memory.current` is below 12e9.
- **Stop point:** declare `board_wait` on CI, and STOP at an APPROVED PR. The worker never merges.

S1–S5 and S8 keep their existing texts.

| Id | Title | Scope | Acceptance criteria | Depends on |
|---|---|---|---|---|
| **TLA1** | Generalised anti-entropy TLA+ model (this story) | `AntiEntropy.tla`, the four instances, 13 new NEGs (including F1 and F2), lane rows | 1. `MC_SessionIndexReconcile` explores 368,784 states, unchanged. 2. Every new MC passes and every NEG fails with exactly its pinned property in the lane | — |
| **FW1** | Extract `pkg/antientropy` from the identity reconciler | Lift the pass, scheduler, claim, `PassNow`, metrics and alerts (§2) out of `proxy_session_index.go` with **no behaviour change**. Identity becomes the first `Plane`. Add `antientropytest.ProbeContract` with the 2.5.1 recordings | 1. The existing identity reconcile tests pass unmodified against the extracted package. 2. The `ProbeContract` suite pins tagged 404 → Gone, the 400 sessionID class → Gone, 5xx/transport → Indeterminate. 3. The §2.8 metrics are emitted and `AntiEntropyDeferredGrowingReapedFlat` fires in a rule unit test seeded with the 74/75 outcome series. Also: add an `MC_SessionIndexReconcile_Rotate` config (identity with `Rotate=TRUE`) to the lane | S1, S2, S3, S4, S5 |
| **ID1** | Single session-registry writer API | `Registry.Create` (existence-checked; origin, parent, fire_id), `Registry.Observe` (update-only, tombstone-gated in-statement; an unknown id is queued for the adopter instead of being minted), `Delete`/`Reap` as state transitions. Move all 13 writers (§1.1 row 1) onto it. The identity reap writes a tombstone for every confirmed harness death. Absorbs S6 and S7's birth half | 1. `PUT /seen`, `PUT /title`, busy snapshot and usagestream on an unknown or tombstoned id create no row (pin test per call site), and a grep check shows no `EnsureSessionRegistered` / `execWithMintedPhrase` caller outside the registry package. 2. A subagent row created through `Create(parent)` is excluded from the top-level count on its first write. 3. A harness-side delete confirmed by the reconciler leaves a tombstone (the obligation behind `ExternalAuthDelete=FALSE` in `AE_SessionRuntime`); the §1.3 SQL is run and its result recorded | S4, S8 |
| **ID2** | Fold `session_origins` and carrier marks into the registry; drop the table | Columns `origin` and `disposition`; a migration backfills them from `session_origins`; readers (sidebar join, `/session-origins`, `ListCarrierOriginMarks`, `ListWorkerSessions`) read the columns; the table is dropped one release later | 1. A failed origin write is impossible by construction: the origin is set in `Create`'s single statement (pin). 2. A reaped and re-adopted worker keeps its `worker` origin from the tombstoned row. 3. `/session-origins` contains no deleted sessions | ID1 |
| **ID3** | Title field ownership; archived marker survives reap | `user_title` and `harness_title` columns; display coalesce; the archived marker lives on the row (kept by S4's tombstone) | 1. A user rename survives the next `SESSION_UPDATED`. 2. Archive → reap → re-adopt → still archived (pin) | ID1 |
| **ID4** | Identity Adopter (lost-create) with parent from the list | The `Adopter` for identity: list-visible sessions with no row are registered within one pass, tombstone-gated, with the parent taken from the list's `parentID`; delete `BackfillSessionParents` (24 h). Absorbs S10 and S7's list half | 1. A session created in the pod with no events gets a row, with its parent, within one pass. 2. A tombstoned id is never adopted. 3. Unlinked children of live parents are not counted as top-level | ID1, FW1 |
| **ID5** | Idempotent routine-fire create (S17 re-scoped) | `Registry.Create(fire_id)`; agentd records `fire_id → session` at create and exposes `GET /workflow/fires/{fireID}`; the engine resolves on transport failure and applies the preserve policy; `orphan_suspect` plus a metric | S17's three criteria, unchanged | ID1, ID2 |
| **ID6** | Agent session tools read the registry (S9 re-scoped) | `session_list` / `session_metadata` read registry rows with a harness-liveness column and `state`; `delete_session` / `session_delete_bulk` resolve phrase and title against the registry | 1. An agent cleanup on the 74/75 snapshot enumerates and deletes all 66 ghosts. 2. Destructive verbs still refuse ambiguous titles | S4, S5 |
| **ID7** | Delete the redundant identity mirrors | Drop `session_phrase_ledger` (the tombstoned row keeps the phrase); remove the register-LRU short-circuit (the LRU becomes a read cache invalidated on `session.deleted`); demote the wsstate session tombstone to a cache; workspace delete purges registry rows (A-G13); add a tombstone retention GC with the lateness bound | 1. A reaped then re-registered session keeps its phrase with the ledger table gone (pin). 2. A same-replica `Register` after a delete never reports success without a row. 3. A workspace delete leaves no registry rows after the GC window | ID1, ID2, RT1 |
| **RT1** | Session-lifecycle event stream | Transactional outbox `session_lifecycle_outbox` written in the registry's transition transaction; publisher to `pkg/eventbus` topics `session.{id}.created/turn_ended/deleted` and `workspace.{id}.deleted`; consumer-group helper | 1. Killing the publisher between commit and publish re-publishes on restart (integration test, real PG + Redis). 2. A new consumer group replays the retained window. 3. A trimmed cursor is reported by a metric, not silently skipped | ID1 |
| **RT2** | Board claims follow session death (S11 re-scoped) | The `board` consumer of `session.deleted` clears or deposes claims; the runtime orphan reaper (framework plane `runtime.claims`) probes the registry (tombstone = Gone, absent = Indeterminate); `board_death` reads the tombstone; retention skips claimed sessions; dead `pending_input` claims use the Keep class plus a notice; the #2470 re-mint is removed | 1. Deleting a claimed worker's session frees its fleet slot within one event, and within one tick with the event dropped. 2. A live, list-invisible worker never loses its claim (pin for `NoLiveClaimReaped`). 3. Retention never deletes a live-claimed session | RT1, FW1, S4 |
| **RT3** | Subscription edges follow subscriber death | The `session.deleted` consumer drops edges; plane `runtime.subscriptions` reaps dead subscribers; a transient `ResolveSessionRef` error is Indeterminate, never death; `SubscribeEntity` is tombstone-gated | 1. A dead subscriber frees its slot in the 32-per-entity cap within one tick. 2. A DB error during resolve drops no edges (pin) | RT1, FW1 |
| **RT4** | Inbox and ask-notify terminalize dropped asks (S16 inbox part) | Delete the snapshot union's re-record; plane `runtime.asks` with the hint from the harness's pending asks and a by-id probe; terminalize the ask and resolve the asknotify outbox | 1. An ask the harness dropped stops re-presenting and re-notifying within one snapshot. 2. A live ask missing from one snapshot is not terminalized (probe veto) | FW1 |
| **RT5** | Phantom busy cannot refuse a creation (S18 re-scoped) | `activeSess` consumes `turn_ended`; the `MaxActiveSessions` gate calls `PassNow(runtime.activesess)` (≤ 2 s, fail closed); the heal scope is the workspaces with a non-empty active set, not `knownPhases` | S18's three criteria, unchanged | FW1, RT1 |
| **CF1** | Typed desired-state manifest per workspace | `Manifest{Rev, Entries[{Kind: mcp\|credential\|allow_dir\|prompt\|role, Key, Hash, State: present\|removed, RestartClass}]}`, built from Postgres; auto-apply bindings derived at build time (no stored `auto` rows); `removed` records kept for N revisions; one `configplane.Changed(ws)` notify called by every config writer (MCP CRUD/bind/unbind/auto-apply, credentials, settings, prompts, roles) | 1. Deleting an auto-apply rule removes its servers from the next manifest, and they no longer count toward `max_mcp_servers_per_workspace`. 2. Every listed writer triggers exactly one notify (table-driven pin). 3. Changing `allowedExternalDirectories` changes the manifest rev | — |
| **CF2** | agentd apply-and-converge loop | Per-entry apply **and remove** (including the last provider and the zero-provider batch, B-G3); `restartRequired` honoured: dispose when no turn is active, else the derived banner; report `applied_rev`, `loaded_rev` and per-entry state in CRD status; `pending_refresh` derived from the report (the independent flag is deleted) | 1. An unbound MCP server's tools and env vanish from the running opencode within one pass plus the idle dispose, with no manual reload. 2. Removing an allow-pattern revokes it on a running pod. 3. A zero-provider resync keeps the MCP and model blocks (regression test); status never reports converged while `loaded_rev < applied_rev` (pin for `RemovedNeverLive`) | CF1, FW1 |
| **CF3** | Dead credential entries removed (P3 hygiene) | The converge loop and the boot credential sweep delete store entries the manifest marks `removed` (not only empty keys) | 1. After an unbind, the 2.x store holds no entry for that provider, and that survives a pod restart. 2. Removing the last provider removes its entry | CF2, `tsk-claret-octave-upholds` |
| **LC1** | Controller: no pod under a Suspended CR; owned objects converge | `handleSuspending` propagates the pod-delete error (requeue); `handleSuspended` re-checks for and deletes a pod; `ensureWorkspaceServiceAccount` becomes create-or-update of the IRSA annotation (B-G4, B-G10) | 1. A pod-delete failure during suspend is healed within one requeue (envtest). 2. Changing `BedrockInvokeRoleArn` updates existing SAs on the next reconcile | — |
| **LC2** | DB row ↔ CR sweep and the create protocol | Plane `lifecycle.rows`: hint = a direct CR List, probe = a CR GET; soft-delete rows whose CR is NotFound (including TTL-terminated); the provisioning → active create protocol (§2.6); `markDeleted` retried; `maxWorkspacesPerUser` calls `PassNow` before refusing | 1. A ghost row stops counting toward `maxWorkspacesPerUser` after one sweep. 2. An orphan CR whose DB insert failed is adopted or reported, never invisible. 3. A watcher-cache miss alone never soft-deletes (pin for `NoLiveWorkspaceReaped`) | FW1 |
| **LC3** | Watcher re-list and `workspace.deleted` consumers | Periodic informer re-list; first-sighting Active fires `onPhaseChange`; outbox cleanup consumes `workspace.deleted`; the activity tracker marks a flush done only after the patch succeeds (B-G14, G15, G16) | 1. A DELETE missed in a 410 gap is removed from `knownPhases` within one re-list. 2. A deleted workspace leaves no outbox keys. 3. A failed activity patch is retried on the next flush | RT1 |

Dependency summary:
- **Wave 1:** S1–S5, S8, LC1.
- **Wave 2:** FW1 (after S1–S5), ID1 (after S4, S8), RT1 (after ID1).
- **Wave 3:** CF1 (no dependencies), CF2 (after CF1 and FW1), RT2 (after RT1, FW1, S4).
- **Wave 4:** ID2–ID7, RT3–RT5, LC2, LC3.
- **Wave 5:** CF3 (after CF2 and `tsk-claret-octave-upholds`).

Board actions for the orchestrator. This worker does not import the plan; that is the orchestrator's decision.
- **Create** FW1, ID1–ID7, RT1–RT5, CF1–CF3 and LC1–LC3 as stories in `epc-salted-dune-seizes`, with the edges above.
- **Delete** S13, S15 and S16.
- **Rewrite** S9 → ID6, S10 → ID4, S11 → RT2, S12 → CF1/CF2, S14 → LC1/LC2/LC3, S17 → ID5 and S18 → RT5. These can be done by updating the paused stories in place, which keeps their history.
- **Merge** S6 and S7 into ID1 (and S7's list half into ID4).
