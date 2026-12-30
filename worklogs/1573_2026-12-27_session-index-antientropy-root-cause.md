# Session-index ↔ harness anti-entropy: root cause, TLA+ model, gap inventory

Story `tsk-marble-rosemary-dines`, 2026-12-27. Workspace `091fa3f6-e81c-4cbc-93c4-ce2eeb7ef707`. Code at `origin/main` `fec864f71`.
The production code was read and never modified. The only repo change is the TLA+ model, its configs, the lane rows and the README mapping.
Supporting files are in `/workspace/session-antientropy/`:
- `repro/`: the live snapshots, plus two scratch reproduction tests that were run and are not committed.
- `inventory-A.md` and `inventory-B.md`: the per-pair code read-outs, with file:line citations.

---

## 0. Summary

The 74/75 is two unrelated ghost classes. Neither one can converge with the code as it stands, and neither can be deleted with the tools users and agents have.

| Class | Count | What the rows are | Why they never converge | Why deleting them fails |
|---|---|---|---|---|
| **A: empty "New chat"** | **55** | Count-zero, untitled `session_index` rows keyed by **32-hex ids (pi-adapter format, `pkg/agent/pi/adapter.go:1018-1019`)**. They are not opencode ids. | The #1850 by-ID probe sends `GET /api/session/<hex>` to opencode **2.5.1**. That returns **400 `InvalidRequestError`** ("Expected a string starting with ses"), not the tagged 404. `classifyV2Error` leaves it untyped, so the result is `reap_deferred_probe` **every pass, forever**. This is **H1, confirmed in a refined form.** | The same 400 comes back on `DELETE` (`SessionDeleteV2`). `HardDeleteSession` errors, no effects run, and the REST DELETE returns 502. The agent's `delete_session "New chat"` resolves titles against the **harness** list, so it is a `not_found` that never reaches the platform. |
| **B: history-bearing Dec-26 subagents** | **11** (+1 transient, 22:20 today) | `ses_` rows (created 2026-12-26 23:23 → 12-27 03:12, the settings-audit run's window) with `message_count > 0` and no parent link (they count as top-level). The harness answers a definitive **404 SessionNotFoundError**. | `DefaultReapGuard` refuses every row with history, so the result is `kept_for_operator` on every pass, forever. This is **H3, confirmed.** No surface shows these rows, nothing purges them, and the quota counts them. | They were never targeted: the agent cleanup built its target list from `session_list`, which is the **harness** list, and these rows aren't in it. Deleting them by title cannot resolve. **Deleting by phrase or harness id would work**: the 2.x 404 is an idempotent success, so the effects run. |

What the earlier cleanup actually did: every one of the ~158 `session_delete_bulk` "done" items **did** tombstone its row. 167 phrases appear in the cleanup manifest, and only the 8 deliberately kept are still in the index (`repro/registry.json`). The bulk delete did not fail. It was **structurally blind**, because no agent-side tool lists the platform's index. That is a new cause, **N3**.

The live reproduction (`repro/zz_repro_7475_test.go`) runs the production `runSessionIndexReconciliation` and `HardDeleteSession` against the recorded 2.5.1 wire. After 10 passes it ends at **74 rows against 8 live**: `reaped=0`, `reap_deferred_probe=495` (55 × 9), `kept_for_operator=99` (11 × 9). The hex HardDelete fails with a 400 and leaves no effects. The `ses_` HardDelete succeeds and the row is tree-deleted.

---

## 1. Evidence

### 1.1 Live snapshots, taken 2026-12-27 22:2x Z from inside the workspace pod

- **Platform index.** `GET /internal/v1/session-registry` (pod identity, read-only) returns **84 rows** with a minted phrase. These are `ListSessionIndex` rows, children included (`api/internal/handlers/pod_session_registry.go:74-106`).
- **Harness.** The opencode 2.5.1 `GET /api/session` cursor walk to exhaustion returns **17 sessions**: 1 page of 17, then an empty page. The 8 kept sessions, plus new workers and subagents created since the cleanup.
- **Diff.** index ∩ harness = 17. The harness has no session missing from the index. **Ghosts: 67**:
  - 55 with a 32-hex id. Every one answers `400 {"_tag":"InvalidRequestError","message":"Expected a string starting with \"ses\"…"}`.
  - 12 with a `ses_` id. Every one answers `404 {"_tag":"SessionNotFoundError"}`. Decoding the opencode ids gives creation times of 11 between 2026-12-26 23:23 and 2026-12-27 03:12, plus 1 at 22:20 today.
- The settings-audit output files (`/workspace/settings-audit/*`) are timestamped 2026-12-26 23:34 → 12-27 03:25. That is the same window: the 11 rows are the settings-audit subagent tree.
- The kept-8 phrases in the cleanup manifest are still indexed. None of the 159 deleted phrases are. None of the 12 `ses_` ghost phrases appear in the manifest.

### 1.2 Reproductions (both scratch: run, then removed from the tree)

1. `repro/zz_repro_antientropy_test.go` runs the production `opencode.Client.SessionGetV2` against the **live** harness of this pod:
   - hex id → `definitiveGone=false`, the `400 InvalidRequestError`.
   - `ses_` ghost → `definitiveGone=true`, the tagged 404.
2. `repro/zz_repro_7475_test.go` is a handlers-package test. It seeds the 74/75 snapshot: 8 live, 55 hex rows with count 0 past the grace, and 11 history rows with the harness gone. The probe and the delete are answered by the real `opencode.Client` 2.x seam against an httptest server that replays the recorded wire. Output:
   ```
   after 10 passes: index rows=74 (harness=8) reaped=0 deferred_probe=495 kept_for_operator=99 deletedTree=0
   HardDelete(hex ghost) err=DELETE /api/session/…0001 (2.x) returned 400: {"_tag":"InvalidRequestError",…} deletedTree=false marked=false
   HardDelete(ses_ ghost) err=<nil> deletedTree=true marked=true
   pod route classifies the hex failure as absent(404)=false (else 502)
   ```
3. TLC counterexamples for each defense (§4).

Reconcile metrics. I could not scrape production Prometheus from the pod. From the code and the reproduction, the outcome set this workspace emits is fixed: on every claimed pass, `reap_deferred_probe` +55 and `kept_for_operator` +11, with `reaped` flat. The metric is `session_index_reconcile_outcomes_total`, `api/internal/services/sessionindex/service.go:72-75`. Alerting on `reap_deferred_probe` growing while `reaped` stays flat would have caught this.

### 1.3 What is not determinable from the pod, and the query that settles it

The **birth** path of the 55 hex rows is unknown. The pod-side surface exposes only `(session_id, short_id)`, not `created_at`, `title`, `last_seen_at` or `message_count`. opencode never mints such ids, so they came from a writer that accepts **arbitrary ids**. Six writers call `Register` → `EnsureSessionRegistered` (an `INSERT … message_count 0`, `api/internal/services/database/short_session_ids.go:88-115`) with no harness-existence check:
- `MarkSessionSeen` (`PUT /sessions/:id/seen`, `api/internal/services/workspace/workspace_service.go:2170-2180`);
- `RenameSession` (`:2248-2258`);
- the board gap sweep (`pkg/board/session_index_sweep.go:127`);
- `proxy_busy_snapshot.go:403`;
- `proxy_usagestream.go:547`;
- `POST /internal/v1/session-register`.

The most likely source is a pi-adapter dispatch against this workspace, or a client holding pi-era ids that calls `/seen`. The wrong-harness dispatch class is #2168. This query against the API DB settles it:

```sql
SELECT session_id, short_id, title, message_count, created_at, last_seen_at, last_message_at, parent_session_id, archived
FROM session_index
WHERE workspace_id = '091fa3f6-e81c-4cbc-93c4-ce2eeb7ef707'
  AND (session_id !~ '^ses' OR session_id IN (<the 12 ses_ ghost ids from repro/ghost-ids.json>))
ORDER BY created_at;
```

How to read the result:
- `last_seen_at` set while `last_message_at` is NULL implicates `/seen`.
- All `created_at` values inside the Dec-5 #2168 window implicate the wrong-harness dispatch.
- For class B, `parent_session_id IS NULL` together with `created_at` after the parent's delete means the row was resurrected (**N1**). `created_at` on Dec 26 means the parent link was never mirrored (**N2**).

Whatever the birth path, every one of these writers is a gap, and the fixes cover all of them (G4).

---

## 2. Root causes: hypotheses H1–H6, plus new causes

| # | Hypothesis | Verdict | Evidence |
|---|---|---|---|
| **H1** | 2.x probe indeterminate | **CONFIRMED (refined).** For unknown **`ses_`** ids the 2.x probe is definitive (tagged 404 → `agent.SessionNotFoundError`, `pkg/agent/opencode/client_245.go:128-137`). For **non-`ses` ids** it answers 400 `InvalidRequestError`. That passes the client-side `validateSessionID` (`^[A-Za-z0-9_-]{1,128}$`, `pkg/agent/opencode/loopback.go:117`), is classified untyped, and goes to `default:` → `reap_deferred_probe`, which pins the counter at threshold forever (`api/internal/handlers/proxy_session_index.go:400-413`). The cause of the 55. | live probe, repro 1 and 2, TLC `NEG_ProbeIndeterminateForever` |
| **H2** | 15 s serial-probe budget | **REFUTED as the cause here; CONFIRMED as a latent starvation class.** 55 localhost probes take well under 15 s (the live probe takes about 1 ms each; the repro's 10 passes ran in 0.6 s). But the pass processes rows in a fixed `ListSessionIndex` order (`api/internal/services/database/database.go:1217`) and re-probes permanently indeterminate rows on **every** pass (`:411`). Under a slow pod, the 15 s deadline (`proxy_session_index.go:306`) is spent on the same head rows each time, and the tail never gets probed. TLC found this independently: modeling finding **F1** (§4.3). | code; TLC F1 |
| **H3** | history rows never reaped; deletes not tombstoning | **CONFIRMED (first half); REFUTED as stated (second half).** `DefaultReapGuard` admits only `message_count == 0` (`api/internal/services/sessionindex/service.go:459-467`). Rows with history go to `kept_for_operator`, whose only outputs are a metric and an aggregated Warn (`proxy_session_index.go:451-465`). No operator surface exists, nothing purges, and the quota counts them (`database.go:1167-1175`: `deleted_at IS NULL` is the only exclusion). The platform's deletes **did** tombstone every row they targeted (§0). These 11 rows were never targeted (N3). When the targets resolve, the deletes work: the 2.x tagged 404 is an idempotent success (`client_245.go:399-400`, the Act arm `cmd/workspace-agentd/sessionstate_wiring.go:1627-1637`), so `PropagateSessionDeleted` runs. | registry diff, repro 2 |
| **H4** | sidebar-only trigger | **CONFIRMED.** The only caller of `ReconcileSessionIndex` is `api/internal/server/router.go:1585`. The quota gate (`api/internal/handlers/proxy.go:725-739`) and the quota surface (`proxy.go:584-614`) never trigger a pass. A workspace nobody views never converges. | grep, TLC `NEG_SidebarOnlyTrigger` |
| **H5** | list pagination | **REFUTED.** `listSessionsV2` walks the cursor to exhaustion, with a 40-page ceiling that is a loud error (`pkg/agent/opencode/adapter_v2.go:167-185`). Verified live: 17 rows, then an empty page. The list is only a hint in any case: every reap is probe-confirmed. Residual: the V1 arm is silently capped at 100 (`adapter_v2.go:161-166` comment), which is safe because the probe still vetoes. | live walk |
| **H6** | "New chat" mints rows early | **REFUTED for `POST /sessions/new`.** The harness create comes first (`workspace_service.go:1884`), then `Register` (`:1901`). A never-used chat leaves a *live* empty session with a row, which is not a ghost. **The class it was reaching for exists elsewhere**: N4, rows minted for ids the harness doesn't have. | code |

**New causes, not on the H-list:**

- **N1: resurrection after a done delete (no durable tombstone).** `MarkSessionIndexDeleted` stamps `deleted_at`, and then `DeleteSessionTree` **hard-deletes** the row. The durable death mark dies with it (`database.go:1307-1346`). The only remaining tombstone is the wsstate key, with a **30-minute TTL** (`api/internal/services/wsstate/redis.go:37`). Only the `RecordMessage` drain, the usagestream context path and the count walks consult it (`sessionindex/service.go:519`, `proxy_usagestream.go:415`, `proxy_session_index.go:686`, `:1068`). **`Register` never consults it** (`sessionindex/service.go:186-205`). On top of that, the register LRU is **not evicted on delete** (`:166-171`), so a same-replica `Register` call reports success with no row behind it. Any row-creating writer after 30 minutes (late events, an open tab's `/seen`, the board gap sweep for a claim on a deleted session) re-mints the row. If the writer is a message event the row has history and is a permanent `kept_for_operator` ghost. #1889's phrase ledger then hands the resurrected row its **original phrase**, so it looks like the same session. TLC: `NEG_DeleteWithoutTombstone`.
- **N2: children whose parent link was never mirrored count as top-level, and tree deletes miss them.** `CountTopLevelSessions` and `DeleteSessionTree` both rely on `parent_session_id`, which only `UpsertParent` writes. Its sources are:
  - the `SESSION_UPDATED` bridge, which fires only for title or parent updates (`api/internal/services/usagestream/consumer.go:1025-1026`);
  - `fetchAndPersistTitle`, on the proxy-send path only (`proxy_handlers.go:206`, `:1182`);
  - a once-per-24h `BackfillSessionParents` (`proxy_session_index.go:1142-1188`, marker TTL `wsstate/redis.go:67`).

  The row-creating upserts (`UpsertSessionMessage`, `EnsureSessionRegistered`, …) insert `parent_session_id NULL`. When opencode deletes the subtree with its parent, the harness side dies, but an unlinked child row survives the platform's tree delete and is counted as top-level.
- **N3: no agent surface lists the platform index.** `session_list` and `session_metadata` read the **harness**, and title and alias resolution (`cmd/workspace-agentd/session_ref.go:597-628`) reads the harness list. Index-only ghosts are therefore invisible to the agent and unresolvable by title. The agent cleanup could only delete what the harness still had. A ghost is visible only in the user's sidebar, and the user's REST DELETE fails for class A (the 400).
- **N4: arbitrary-id row minting.** The six `Register` call sites listed in §1.3 mint `session_index` rows for ids the harness never had, with no existence check. One example is `MarkSessionSeen` on a stale URL. This is the birth path class for A.
- **N5: the delete path fails for ids the harness rejects.** `SessionDeleteV2` treats only the tagged 404 as idempotent (`client_245.go:396-402`). A 400 for a non-`ses` id is an error, so `HardDeleteSession` returns it before the effects (`proxy_handlers.go:799-801`), and the pod route maps it to 502 (`api/internal/handlers/pod_session_archive.go:209-217`). The user cannot remove a class-A row by any means.
- **N6: a delete reported done can leave a counted row.** `PropagateSessionDeleted` logs and swallows errors from the death mark and from the row delete (`proxy_handlers.go:862-867`), and `HardDeleteSession` still returns nil. If both DB writes fail, the caller gets *done*, the row stays counted, and the 30-minute wsstate tombstone is the only guard. The pass never sees death-marked rows either: `ListSessionIndex` filters `deleted_at` (`database.go:1216`), so a death-marked row whose delete failed lingers forever. It is uncounted, but it is a leak.
- **N7: the quota counts board workers and preserved routine sessions** (inventory-A G1/G2). Workers are created parent-less, and `CountTopLevelSessions` filters only on `parent_session_id`. That contradicts its own doc comment ("the children/workers excluded", `database.go:1162-1166`). Up to 50 retained workers, plus every PreserveAlways routine session, consume the 75.

---

## 3. Ranked inventory of every platform↔harness mirror

Severity: **P0** = data loss or security now. **P1** = user-blocking, quota-blocking, or a security gap. **P2** = user-visible drift. **P3** = hygiene. "Quota" names the cap the mirror feeds. The detailed citations for each row are in `inventory-A.md` (A-Gn) and `inventory-B.md` (B-Gn).

| Rank | Pair (mirror ↔ truth) | Writers / deleters / SoT | Existing anti-entropy | Failure modes | Quota | Sev | Visible |
|---|---|---|---|---|---|---|---|
| 1 | **`session_index` top-level rows ↔ harness sessions** | 13 row-creating writers (`Register` + 7 upserts); deleters: `PropagateSessionDeleted`, the reconcile reap, the read-path reap; SoT: harness | #1340 pass: sidebar-only trigger, 30 s claim, N=2, grace 15 min, by-ID probe, 15 s deadline, reaps count-zero rows only | **stale/orphan:** ghosts never converge (H1 non-`ses` ids, H3 history rows, H4 no trigger, F1 starvation); **double:** resurrection after delete (N1); **lost delete:** N5, N6; **lost create:** list-visible harness sessions without a row are never adopted (the pass only reaps) | **Top-level 75** | **P1** | yes: 74/75, creation 429 |
| 2 | **Top-level quota count ↔ "real top-level sessions"** | `CountTopLevelSessions` `database.go:1167` | none | counts workers and preserved routines (N7), unlinked children (N2), and kept-for-operator ghosts (H3) | Top-level 75 | **P1** | yes |
| 3 | **Durable tombstone ↔ deleted sessions** | wsstate key (TTL 30 min) + `deleted_at` (dies with the row); writers do not consult it consistently | none | resurrection (N1); LRU false success (A-G5); a done delete leaving a counted row (N6) | Top-level 75 | **P1** | yes |
| 4 | **Board claims (`assignee_session`) ↔ harness sessions** | spawner; claim/lease writers; nothing on session delete | phantom reap (5 min grace), resume reconcile (300 s), lease ladder, #2470 gap sweep (re-mints!) | a deleted worker's claim lingers; the gap sweep resurrects its row (A-G3); `board_death` can never prove death after a successful delete (A-G4); dead `pending_input` claims are exempt (A-G9); retention can delete a claimed worker (A-G8) | **Workers n/25** (claims) | **P1** | yes |
| 5 | **MCP bindings (DB) ↔ rendered harness config / running opencode** | handlers + `mcp_store`; agentd `applySecretsBatch` | `secretsreconcile` 60 s on the manifest hash (file level only) | `restartRequired` discarded (`cmd/workspace-agentd/secrets.go:1325`): adds never load, and **removed servers and their secrets stay live** (B-G1); only Bind notifies (B-G6); orphan auto bindings (B-G7); zero-provider resync drops MCP (B-G3, suspected) | `max_mcp_servers_per_workspace` (orphan auto bindings count) | **P1** | yes |
| 6 | **Credentials ↔ harness credential store (the IRSA class)** | injection rows; `PushCredentials`; the IRSA SA annotation | `secretsreconcile` (manifest tier); boot sweep | **revoked keys never deleted** from the 2.x PVC store (B-G2); IRSA annotation never re-applied (B-G10); create-time seeds never repaired (B-G9) | none | **P1** (security) | partly |
| 7 | **Workspace CR ↔ pod** | controller | 15 s reconcile + owns(Pod) | orphan running pod under a Suspended CR (pod-delete error ignored, B-G4) | max-active (CR phase) | **P1** | no (cost/PVC) |
| 8 | **Workspace DB row ↔ CR** | `CreateWorkspace`; the fire-and-forget `markDeleted` | **none** | ghost DB row after a failed soft-delete or TTL termination (B-G8); orphan CR after a failed insert and a failed cleanup (B-G13) | `maxWorkspacesPerUser` | **P2** | yes |
| 9 | **`session_origins` ↔ sessions** | spawner, routine engine; only the transient carrier tails delete | none | orphan marks forever, unbounded `/session-origins`; a resurrected row re-inherits its `worker` mark (A-G6); a lost mark lets a worker escape the 50-session retention (A-G7) | worker retention 50 (indirect) | **P2** | Workers folder |
| 10 | **Short ids / phrase ledger / register LRU** | `EnsureSessionRegistered`, `execWithMintedPhrase`; ledger never deleted | short-id backfill (25 per pass) | LRU not evicted on delete (false success); the ledger re-hands the old phrase to a resurrected ghost; `DeleteSessionIndex` has no production caller (A-G13) | none | **P2** | transient |
| 11 | **Kept-for-operator rows ↔ operator decision** | the reconcile pass | none (metric + Warn) | never surfaced, never purged, counted | Top-level 75 | **P2** | no (that is the gap) |
| 12 | **`board_subscriptions` ↔ subscriber sessions** | `SubscribeEntity`; dropped only when a delivery fails | wake worker (30 s, drop on delivery only) | dead subscribers keep their places in the 32-per-entity cap (A-G10); a transient DB error can drop a live subscriber's edges (A-G15) | 32 per entity | **P2** | missing wakes |
| 13 | **Trigger fire sessions / routine carriers** | engine + agentd teardown | carrier reap bypass (`proxy_session_index.go:341-354`) | preserved routine sessions have no retention (A-G2, also counted in quota); a transport failure orphans a harness session (A-G12); a failed carrier-mark cleanup leaves the mark permanently | Top-level 75 | **P1** (accumulation) | yes |
| 14 | **Permission / allowed-dirs / admin prompt / agent roles ↔ `agent-config.json`** | bootstrap only | none: the resync discards them (`resync_secrets.go:247`) | a revoked allow-pattern stays live on running pods; prompts go stale (B-G5) | none | **P2** | yes |
| 15 | **Session title** | user rename vs harness `SESSION_UPDATED` (last writer wins) | none | the user's rename is clobbered (B-G11) | none | P2 | yes |
| 16 | **Inbox / ask-notify ↔ harness asks** | projection, snapshot re-record | 24 h TTL | zombie asks re-presented and re-notified for up to 24 h (B-G12) | 10 per session | P2 | yes |
| 17 | **activeSess (busy) ↔ harness status** | send / turn end | 60 s self-heal (Active only) | phantom busy for up to 60 s blocks `MaxActiveSessions`; not healed for workspaces missing from the watcher | MaxActiveSessions | P2 | yes |
| 18 | **`pending_refresh` banner ↔ the need to reload** | LLM binding changes only | none | not set for MCP, allowed-dirs or prompt changes | none | P2 | yes |
| 19 | **Watcher `knownPhases` ↔ CR** | initial List + Watch | none (no periodic re-list) | stale entries after a 410 (B-G14) | none | P3 | no |
| 20 | **Outbox keys, activity annotation, session_alerts, archived marker, context_used** | see inventory-B §5 | various TTLs / heal-on-read | orphan keys (B-G15); a lost activity flush (B-G16); a reap+re-register drops the archived marker | none | P3 | minor |

---

## 4. TLA+: `spec/tla/SessionIndexReconcile.tla`

What it models:
- **Actors.**
  - Harness: create, `/sessions/new`, delete, store reset, list visibility.
  - Index writers: late event upserts, and `Register` on any id, including foreign ids.
  - Deleters: the two-step `HardDeleteSession` with partial failure, plus an operator purge.
  - The reconciler: pass, list snapshot, miss counter, guard, a by-ID probe with a **budget of 1 per pass**.
- **Bounds.** Three ids (two `ses`-shaped, one foreign) and `MaxEnv = 4` environment events.
- **Knobs.** `Probe`, `ProbeDefinitive`, `Background`, `Tombstone`, `ForeignDeleteOK`, `SurfaceKept`. All are TRUE in the fixed protocol. The README maps each one to today's code.

### 4.1 Results (TLC 1.8.0, vendored jar, run through `spec/tla/run-tlc-lane.sh`)

| Config | Result | States |
|---|---|---|
| `MC_SessionIndexReconcile` | **PASS**: `TypeOK`, `NoLiveReap`, `EventuallyConverges`, `QuotaCountsOnlyReal`, `DeleteTombstones` | **368,784 distinct** (1,813,513 generated), depth 28, constraint prunes 0 |
| `NEG_ListOnlyReap` | fails with exactly **`NoLiveReap`** (rc 12) | (counterexample) |
| `NEG_ProbeIndeterminateForever` | fails with exactly **`EventuallyConverges`** (rc 13) | (counterexample) |
| `NEG_SidebarOnlyTrigger` | fails with exactly **`EventuallyConverges`** (rc 13) | (counterexample) |
| `NEG_DeleteWithoutTombstone` | fails with exactly **`DeleteTombstones`** (rc 13) | (counterexample) |

The lane rows are `models.tsv` `MC_SessionIndexReconcile 368784 480000 100` and four rows in `negatives.tsv`.

### 4.2 The counterexamples and what each one means for the code

- **`NEG_ListOnlyReap` (`Probe = FALSE`).** `CreateNew(a)` → the grace lapses → `ToggleVis(a)` (a live session drops out of the list) → pass 1: miss → pass 2: `ReapClass` → **the row of a LIVE session is reaped**.
  - *Code:* the #1850 probe (`proxy_session_index.go:386-414`) is load-bearing and must stay in every reap path. That includes any new background reconciler and any count-based quota exclusion. A list miss alone must never delete a row or exclude it from the quota.
- **`NEG_ProbeIndeterminateForever` (`ProbeDefinitive = FALSE`).** `ArbitraryMint(f)` → the grace lapses → passes repeat forever: threshold → probe → *indeterminate* → deferred, with the counter pinned. A lasso, so `EventuallyConverges` is violated. This is the 55 rows.
  - *Code:* deferral needs a definitive exit. Classify "this id can never be a harness session" as absent. Either check it at the seam (the bound harness's id grammar; `^ses` for opencode) or treat the 2.x `400 InvalidRequestError … sessionID` as `ErrSessionNotFound` in `classifyV2Error` / `getSessionV2`. Bound genuine transport indeterminacy with a deferral counter and an alert, never an infinite silent retry.
- **`NEG_SidebarOnlyTrigger` (`Background = FALSE`).** A ghost exists and no view is open. `StartPass` is never enabled, so the weak fairness on the reconciler is vacuous.
  - *Code:* a per-workspace background tick (the board reconciler's cadence class) that does not depend on `router.go:1585`. The quota gate should also run a pass, at least a synchronous bounded one, before it refuses at the cap.
- **`NEG_DeleteWithoutTombstone` (`Tombstone = FALSE`).** `CreateNew(a)` → `DeleteRequest(a)` → `DeleteEffects(a)` (*done*) → a late `MessageEvent(a)` re-mints the row **with history** → the guard keeps it, counted forever.
  - *Code:* N1. Make the tombstone durable: keep the `deleted_at` row as a tombstone instead of hard-deleting it, or keep a `session_tombstones` table. **Every** row-creating writer consults it, including `EnsureSessionRegistered` and all `execWithMintedPhrase` legs, and the pass reaps tombstoned rows regardless of history. Evict the register LRU on delete.

### 4.3 Modeling finding F1: decided rows starve the probe budget

The first fixed model re-probed every row at threshold on every pass. TLC (367,424 distinct states) found a lasso that violates `EventuallyConverges` and `QuotaCountsOnlyReal`: a surfaced history row is processed first and spends the pass's only probe, and the count-zero ghost behind it is never probed.
- *Code:* H2's real form. The production pass orders rows deterministically and re-probes permanently deferred rows every pass, inside a 15 s deadline. The fix is to never re-probe a decided row, rotate the probe order (oldest-deferred first), and persist progress across passes. The fixed model encodes "decided rows are not re-probed".

### 4.4 What the model does not cover

- Carriers (#1901) are not modeled: they reduce to `ReapClass` admitted with history, which is a strictly stronger reap that the probe still gates.
- Parent and child structure (N2) is not modeled; it is an extra writer for `parent_session_id`.
- Lost-create adoption is not modeled: the fix design adds it, but a live session that stays list-invisible could not be adopted.
- Time is abstracted to grace lapse plus fairness.

---

## 5. Fix design and Sprint-Board-ready stories

Each story below has its scope and 2–3 acceptance criteria. "TRW" marks the stories `tsk-rich-thimble-wounds` already covers.

**S1 (TRW): a definitive verdict for ids the harness can never hold.** Scope:
- the opencode 2.x seam: `classifyV2Error` / `getSessionV2` / `SessionDeleteV2` map the 400 `InvalidRequestError` (sessionID params) to `ErrSessionNotFound`, or the adapter rejects ids outside the bound harness's grammar with `ErrSessionNotFound` before any wire call;
- delete treats it as an idempotent miss.

Acceptance criteria:
1. The 55-hex-row snapshot converges to 0 hex rows within 2 passes plus the grace, in an integration test against the recorded 2.5.1 wire.
2. `DELETE /sessions/<hex>` returns 204 and tombstones the row.
3. A pin test shows a transport or 5xx error stays indeterminate.

**S2 (TRW): a background reconciler tick and a quota-gate pass.** Scope:
- a per-workspace tick for Active workspaces (cross-replica claim, the 30 s cadence class), independent of the sidebar;
- `EnforceMaxActiveSessionsOnCreate` runs one bounded synchronous pass before it refuses at the cap.

Acceptance criteria:
1. A workspace with ghosts and no sidebar traffic converges in a test that never calls `GET /sessions`.
2. A creation at a cap that is only reached because of ghosts succeeds after the gate's pass.
3. `count_pass_ran` is emitted per tick.

**S3 (TRW): probe progress and rotation (F1).** Scope:
- probes are bounded-parallel (for example 8 at a time);
- the order puts oldest-deferred first;
- decided (kept and confirmed) rows are not re-probed every pass;
- the deferred count is exported and alerts when `reap_deferred_probe` grows while `reaped` stays flat.

Acceptance criteria:
1. 200 ghost rows against a slow (500 ms) probe converge across passes.
2. No row is deferred more than K passes without an alert.
3. TLC `MC_SessionIndexReconcile` stays green.

**S4 (TRW, partly): a durable tombstone and no resurrection (N1, N6).** Scope:
- `deleted_at` rows are retained as tombstones, or a `session_tombstones` table is added;
- `EnsureSessionRegistered` and every `execWithMintedPhrase` leg refuse to (re)mint a tombstoned id;
- the register LRU is evicted on delete;
- the pass reaps or hard-cleans tombstoned rows;
- `HardDeleteSession` reports done only after the tombstone is durable.

Acceptance criteria:
1. A late `RecordMessage` / `Register` / `/seen` / board sweep arriving more than 30 minutes after a delete never recreates a row (integration, real PG).
2. A DB fault in the effects tail returns an error to the caller, not done.
3. `NEG_DeleteWithoutTombstone` stays red and MC stays green.

**S5 (TRW): kept-for-operator rows surfaced, purgeable, and excluded from the quota after confirmation.** Scope:
- `GET /workspaces/:id/sessions/orphaned` (rows the probe confirms gone that have history), a sidebar "Orphaned (n)" group, and a purge API plus a one-click purge;
- `CountTopLevelSessions` excludes rows confirmed absent for at least N passes.

Acceptance criteria:
1. The 11-row snapshot shows up in the orphaned list and purges to 0.
2. The quota counts 8 after confirmation.
3. A live list-invisible session is never listed as orphaned.

**S6 (new): no row minting for ids the harness doesn't hold (N4).** Scope:
- `MarkSessionSeen` and `RenameSession` become update-only (404 on an unindexed id), or probe-gate the mint;
- the board gap sweep mints only after a by-ID probe confirms the session is live;
- the busy-snapshot and usagestream `Register` calls skip ids that fail the harness grammar.

Acceptance criteria:
1. `PUT /seen` on a nonexistent id creates no row.
2. Each of the 6 `Register` call sites has a pin test.
3. The SQL in §1.3 is run and its result recorded in the story.

**S7 (new): the parent link is mirrored at birth, and tree deletes and the quota do not depend on it (N2).** Scope:
- the row-creating upserts accept a parent when the event carries one;
- `BackfillSessionParents` runs per pass, not once per 24 h;
- the quota and tree delete also use harness truth (the `parentID` from the list) when the index link is missing.

Acceptance criteria:
1. A subagent row minted by a message event carries its parent within one pass.
2. Deleting a parent removes the child rows even when the link was missing at delete time.
3. Unlinked children of live parents are not counted as top-level.

**S8 (new): the quota counts what the owner ruled (N7, inventory-A G1/G2).** Scope:
- `CountTopLevelSessions` excludes `origin IN ('worker','routine','workflow')`, or give those classes their own caps;
- preserved routine sessions get a retention cap like workers.

Acceptance criteria:
1. 50 retained workers plus 10 preserved routine sessions leave the top-level count at the user's own sessions.
2. An hourly PreserveAlways routine cannot exhaust the 75.
3. The quota strip shows each cap's count.

**S9 (new): the agent can see and act on the platform index (N3).** Scope:
- `session_list` / `session_metadata` gain `source: index|harness|both` and flag index-only rows (`ghost: true`);
- `delete_session` accepts index-only rows by phrase and title by resolving against the index as a fallback.

Acceptance criteria:
1. An agent cleanup run on the 74/75 snapshot can enumerate and delete all 66 ghosts.
2. Destructive verbs still refuse ambiguous titles.

**S10 (new): lost-create adoption.** Scope:
- the pass registers list-visible harness sessions that have no row (count-walk seeded);
- tombstone-gated.

Acceptance criteria:
1. A session created inside the pod with no events gets a row within one pass.
2. A tombstoned id is never adopted.

**S11 (new): board claims react to session death (inventory-A G3, G4, G8, G9).** Scope:
- `PropagateSessionDeleted` notifies the board, which clears the claim or deposes the worker;
- `board_death` reads the durable tombstone (S4);
- retention skips claimed sessions;
- dead `pending_input` claims are reaped after an explicit user-visible notice.

Acceptance criteria:
1. Deleting a claimed worker's session frees its fleet slot within one sweep.
2. The gap sweep never re-mints a tombstoned session.
3. Retention never deletes a live-claimed session.

**S12 (new): MCP and permission changes reach the running harness (inventory-B G1, G5, G6, G7, G3).** Scope:
- honor `restartRequired` from `Apply` (dispose/reload, or set `pending_refresh` plus a banner);
- notify on Update, Delete, Unbind and auto-apply changes;
- the resync carries allowed-dirs, the prompt and roles into the manifest hash;
- deleting an auto-apply rule cleans up its auto bindings;
- fix the zero-provider resync.

Acceptance criteria:
1. An unbound MCP server's tools vanish from the running opencode within one reconcile, with no manual reload.
2. Removing an allow-pattern revokes it on a running pod.
3. Orphan auto bindings no longer count toward `max_mcp_servers_per_workspace`.

**S13 (new): credential revocation reaches the harness store (inventory-B G2, G9, G10).** Scope:
- `PushCredentials` deletes providers that are no longer staged, including the last one;
- the IRSA SA annotation is reconciled on every pass;
- create-time LLM and MCP seeds are healed by `secretsreconcile`.

Acceptance criteria:
1. After an unbind, opencode's 2.x store contains no key for the provider, and the state survives a pod restart.
2. Changing `BedrockInvokeRoleArn` updates the annotation on existing workspaces at the next resume.

**S14 (new): workspace CR / pod / DB anti-entropy (inventory-B G4, G8, G13, G14).** Scope:
- `handleSuspended` re-checks for and deletes a running pod;
- `markDeleted` gets retries plus a periodic DB↔CR sweep (soft-delete rows whose CR is gone, including TTL-terminated workspaces; delete orphan CRs);
- the watcher does a periodic re-list.

Acceptance criteria:
1. A pod-delete failure during suspend is healed within one requeue.
2. A ghost DB row no longer counts toward `maxWorkspacesPerUser` after one sweep.
3. An orphan CR whose DB insert failed is removed.

**S15 (new): subscription and origin hygiene (inventory-A G6, G7, G10, G15, G13).** Scope:
- a session-delete hook drops `board_subscriptions` and `session_origins` rows;
- a periodic subscriber-liveness sweep;
- origin-mark repair for workers;
- `DeleteSessionIndex` (index rows plus ledger) is wired into workspace deletion;
- a transient `ResolveSessionRef` error never drops edges.

Acceptance criteria:
1. A dead subscriber frees its slot in the 32-per-entity cap within one sweep.
2. `/session-origins` contains no rows for deleted sessions.
3. A workspace delete leaves no `session_index` or ledger rows.

**S16 (new, P2/P3 bundle): title precedence, inbox zombies, activity flush, outbox orphans (inventory-B G11, G12, G15, G16).** Scope:
- a user rename wins over harness titles (precedence flag);
- the snapshot union terminalizes asks the harness no longer reports;
- the activity flush is marked only after the patch succeeds;
- outbox cleanup on watcher DELETE.

Acceptance criteria:
1. A user rename survives the next `SESSION_UPDATED`.
2. An ask the harness dropped stops re-notifying within one snapshot.
3. A row that is reaped and later re-adopted or re-registered (S4 / S10) keeps its `archived` marker: the tombstone (or adoption record) carries `archived`, and re-registration restores it. Pin test: archive → reap → re-register → still archived.

Inventory §3 row 20, the remaining items, each decided explicitly:
- **archived marker** (inventory-B G17): fixed by criterion 3 above. It depends on S4's durable tombstone, which is where the marker is kept.
- **`session_alerts`**: **accepted, no story.** The existing heal-on-read clears an unresolved alert after 1 h (`sessionalerts/service.go:28-52`). The failure is a false badge for at most 1 h, it does not count toward a quota, and it is documented.
- **`context_used`**: **accepted, no story.** It is display-only, it is backfilled at read time from the CRD, and it is not quota-bearing. Going stale after suspend clears `status.sessions` is harmless.

**S17 (new): routine fires never orphan a harness session on a transport failure (§3 row 13, inventory-A G12, the "#1470 residual" at `api/internal/workflows/engine.go:1268-1275`).** Today, when `executeWithRetry` returns a transport error, the engine has no session id. If agentd created the session mid-attempt, that session survives in the harness with no origin mark. Its index row looks like a manual top-level session and counts toward the 75. If the session has messages, it is never reap-admitted.

Scope:
- The engine sends its `fireID` as an idempotency/correlation key in the execute request.
- agentd records `fireID → sessionID` at session creation (`createOpencodeSession`, `cmd/workspace-agentd/workflow_execute.go:598`), in a small TTL'd store on the PVC.
- agentd exposes `GET /workflow/fires/{fireID}`, which returns the session id and whether the session still exists.
- On the transport-error leg, the engine resolves the id through this endpoint, with bounded retries. It then applies the trigger's preserve policy:
  - preserved: `recordRoutineSessionArtifacts`, which writes the origin mark;
  - otherwise: delete it through the carrier tail.
- If resolution fails, the fire record keeps `orphan_suspect=true` with the `fireID`. A periodic sweep, which can share S2's tick, retries resolution.
- A retried execute that carries the same `fireID` reuses the recorded session and does not create a second one.

Acceptance criteria:
1. Fault-injection test: agentd creates the session, then the connection drops before the response. Within one sweep, the session ends up with a `routine` origin mark (preserved) or is deleted (PreserveNever). It never stays as an unmarked top-level row, and it is never counted as a manual session by `CountTopLevelSessions`.
2. Retrying the same `fireID` after a transport failure creates no second harness session.
3. A fire with an unresolved `orphan_suspect` is visible in the routine's fire history and emits a metric.

**S18 (new): phantom-busy `activeSess` cannot refuse a session creation (§3 row 17, inventory-B §5 activeSess).** Today a lost turn-end leaves a session "busy" in the wsstate active set until the next 60 s `stateReconciler` statusz heal (`api/internal/handlers/proxy_state_reconciler.go:83-104`). Until then, `EnforceMaxActiveSessionsOnCreate` returns 429 "max active sessions reached" (`api/internal/handlers/proxy.go:709-716`). The heal also iterates only `watched`, the workspaces in the watcher's `knownPhases`, so a workspace that is missing there after a 410 (inventory-B G14) is never healed. The 30-min Redis TTL is then the only bound.

The 60 s bound alone is **not accepted**. The refusal is user-facing, and it can be wrong exactly when the user is acting.

Scope:
- **Heal on refusal:** when `ActiveSessionCount >= maxSessions`, `EnforceMaxActiveSessionsOnCreate` first runs one bounded (≤2 s) synchronous `reconcileSessionState` for that workspace, using the existing statusz probe. It then re-checks, and refuses only if the healed count is still at the cap.
- **Heal coverage:** the periodic heal iterates the workspaces that have a non-empty active set, plus `watched`, so it no longer depends on `knownPhases`. S14's periodic re-list fixes the `knownPhases` half itself.

Acceptance criteria:
1. A workspace whose active set has a session the harness reports idle accepts a creation at the cap on the first attempt, with no 60 s wait (unit test with a stub statusz).
2. If statusz is unreachable within the bound, the refusal stays as it is today (fail closed). Pin test.
3. An active-set entry for a workspace absent from `knownPhases` is healed within one reconciler tick.

**Immediate remediation (operator, before any fix lands):**
- The 12 `ses_` ghosts can be deleted **by phrase** with `delete_session` / `session_delete_bulk`, because the 2.x 404 is an idempotent success. The phrases are in `repro/registry.json` against `repro/ghost-ids.json`.
- The 55 hex rows can only be removed with a DB-side `DELETE FROM session_index WHERE workspace_id=… AND session_id !~ '^ses'`, after running the §1.3 query, or after S1 lands.
- I did not perform either. This story is read-only.

---

## 6. What `tsk-rich-thimble-wounds` covers vs what needs new stories

| Gap / cause | Covered by `tsk-rich-thimble-wounds` | Needs a new story |
|---|---|---|
| H1 (non-`ses` probe and delete 400) | **yes** ("a definitive not-found for 2.x"): S1 | — |
| H4 sidebar-only trigger | **yes** ("background per-workspace reconciler tick"): S2 | the quota-gate pass is an addition to S2 |
| H2 / F1 starvation | **yes** ("parallel or bounded-batch probes with progress"): S3 | add the "decided rows not re-probed" and rotation criteria |
| N1 / N6 tombstone durability and resurrection | **partly** ("deletes that ALWAYS tombstone"): S4 | the writer-side consult in `Register` and the upserts, LRU eviction and the done-only-after-durable rule need explicit criteria in TRW, or a split story |
| H3 kept rows surfaced, purge, quota exclusion | **yes**: S5 | — |
| H6 / N4 row minting for absent ids | **partly** ("no index row minted until the harness session exists"; TRW frames this as `POST /sessions/new`, which is already correct) | **S6** (`/seen`, `/title`, board sweep, busy snapshot, usagestream) |
| N2 parent link / unlinked children | no | **S7** |
| N7 quota counts workers and routines | no | **S8** |
| N3 agent blind to the index | no | **S9** |
| Lost-create adoption | no | **S10** |
| Board claims ↔ session death | no | **S11** |
| MCP / permission config ↔ running harness | no | **S12** |
| Credential revocation / IRSA | no | **S13** |
| CR / pod / DB phase | no | **S14** |
| Subscriptions / origins / ledger hygiene | no | **S15** |
| Title, inbox, activity, outbox | no | **S16** |
| Archived marker lost on reap + re-register | no | **S16** criterion 3 (depends on S4) |
| `session_alerts`, `context_used` | — | none: accepted with a stated bound (S16 notes) |
| Routine transport-failure orphan (A-G12, quota-bearing) | no | **S17** |
| activeSess phantom busy blocks `MaxActiveSessions` (row 17) | no | **S18** (the `knownPhases` re-list half is S14) |

My recommendation for TRW: scope it to S1–S5, with S4's writer-side consult made explicit. Its "no index row minted until the harness session exists" item should move to S6, because the `/sessions/new` path it names is already correct and the real minting path is the arbitrary-id `Register` callers. TRW's TLA+ ask is already satisfied by this PR's model. TRW should keep `MC_SessionIndexReconcile` green and the four NEGs red.
