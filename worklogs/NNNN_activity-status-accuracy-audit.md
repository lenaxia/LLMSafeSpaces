# Worklog: Session activity status — the accuracy audit + the phantom-busy heal

Task `tsk-savvy-sequoia-invokes` (project `prj-crimson-radar-endures`, epic
`epc-slick-mosaic-remembers` — the restart-resilience epic). Worktree
`/workspace/lls-activity`, branch `api/activity-status-accuracy`.

**Status:** Complete

---

## Objective

Two deliverables, one critical-path story: (1) land the known gap's fix —
the phantom-busy heal cut in `tsk-viridian-magnet-snorts`
(prj-mossy-textile-reprints) — as this story's first deliverable, and (2)
audit the WHOLE session-activity truth chain and pin every edge, so the
resume-nudge story (`tsk-rich-quadrant-sweeps`, dependency-blocked on this
one) can trust the activity status it must act on.

---

## Work Completed

### 1. The phantom-busy heal (the folded story, `tsk-viridian-magnet-snorts`)

**Root cause (verified in code, then live):** `reconcileSessionState`
(api/internal/handlers/proxy_events.go) iterated `statusz.Sessions` and
cleared the API's activeSess entries ONLY for sessions the pod REPORTS as
idle. On pi pods statusz's session list is the aggregator's cell set —
sessions with a spawned child. A session whose turn died with the pod
(OOM kill / mid-turn restart: the settle event never reaches the API)
and whose child never re-attaches is ABSENT from the report → invisible
to the healer → the stale active entry persists **forever** (the 30-min
Redis TTL is refreshed by SSE activity, and the phantom's whole symptom
is a user watching a latched badge — i.e. connected).

**The fix — three pieces:**

1. **The busy-episode anchor** (`api/internal/services/wsstate/`): the
   Store now records a wall-clock admission stamp per active entry —
   `CheckAndAddActiveSession` stamps unconditionally (admission IS the
   API's busy observation; a re-admission re-anchors: a live turn keeps
   proving itself live, so steering messages never look pre-boot-stale),
   `RemoveActiveSession` drops it. Read via the new
   `GetActiveSessionBusySince`. Redis carries it in a PARALLEL hash
   (`ws:{id}:busy`, field=sessionID, value=unix seconds) written inside
   the SAME atomic Lua scripts that maintain the set (no second round
   trip, no drift), TTL'd identically, HDEL'd on removal, DEL'd on clear.
   Parallel rather than a zset conversion: a new key name is invisible to
   old replicas during a rolling deploy (no WRONGTYPE window); a member
   with no field (the pre-migration window) reads as UNKNOWN and is KEPT
   — never worse than the pre-fix behavior.
2. **The absent-entry pass** (`healAbsentActiveSessions`,
   proxy_events.go): clears activeSess entries the pod's statusz does NOT
   carry, when ALL of: the pod is healthy; the session list is
   authoritative (`sessions_ok` — a failed listing is a measurement gap,
   not an empty set, the #1848 r0 finding 4 posture); and the entry's
   anchor predates the pod's current boot beyond the attach grace
   (`podBoot = now - UptimeSeconds`; UptimeSeconds is agentd's PROCESS
   boot — the epoch the aggregator's truth derives from). A busy flip
   older than the pod cannot be running on it. Grace = 10 min
   (`phantomHealAttachGrace`), absorbing the boot/attach ordering gap,
   cross-replica clock skew on the stamp, and UptimeSeconds truncation.
3. **The one clear discipline** (`clearStaleActiveSession`): the
   present-but-idle pass and the absent pass share it — removeActiveSession
   + the session.status=idle publication (the #786 user-stream copy, the
   #1817 piece-3 phrase keying) so open UIs drop the badge.

**Pins (born-red, mutation-verified 4 mutations):**
`TestReconcileSessionState_HealsAbsentPhantomBusy` (absent + anchor
predates boot + healthy + authoritative → cleared + the idle event
published; mixed with a reported-busy session that must survive),
`_BootWindowFreshKept` (an anchor 5 min BEFORE the boot — inside the
grace — and one post-boot are both KEPT), `_UnhealthyPodNoOps`,
`_SessionListNotAuthoritativeNoOps`, `_UnreachableStatuszNoOps`,
`_UnknownAnchorKept` (a zero stamp via the `zeroStampStore` stub — the
guard no production read path emits today, pinned so it cannot be
silently deleted; added in the round-0 review remediation). Store-level pins:
`TestInMemoryStore_BusySince_*` (stamp at admission, re-admission
re-anchors, removal ends the episode, clear removes all) and
`TestRedisStore_BusySince_*` (stamp+membership in one script, re-anchor
via the `redisBusySinceNow` seam, HDEL on removal, orphaned field never
surfaces — the cross-join, clear removes both keys, the pre-migration
member-without-field reads unknown, malformed stamp reads unknown).

**Mutation matrix (each RED pre-fix / green post-fix):** (1) the heal
never invoked → `_HealsAbsentPhantomBusy` fails ("pre-fix: latched busy
forever"); (2) grace dropped → `_BootWindowFreshKept` fails; (3) the
healthy guard dropped → `_UnhealthyPodNoOps` fails; (4) the sessions_ok
guard dropped → `_SessionListNotAuthoritativeNoOps` fails.

### 2. The truth-chain audit (live-verified on this pod, 2026-12-12 ~01:08Z)

Workspace `08d4585f` (the incident pod). Full chain, leg by leg:

- **Leg 1 — the harness busy truth.** pi: per-child RPC events → the
  supervisor → `piStateAggregator` (busy on `agent_start`, idle ONLY on
  `agent_settled` — the #1632 settle contract; `get_state` corroboration
  reconciles disagreement; `GenerationStart` voids a dead generation's
  busy episode at child respawn). opencode: the sessionstate authority
  (SSE latches joined with the DB listing, stale-grace floors) —
  `sessions_ok` carries the listing verdict.
- **Leg 2 — statusz.** The pod's status surface; the API reads it
  (1 MB cap, #892 D2) and the controller's deep-status poll reads it.
  **Live:** the busy set the CRD projected (3 sessions) matched the
  actually-mid-turn `pi --mode rpc` children exactly (ps: 0df85a12,
  bdd9013f, dc1cc8d4 — mine); a 4th attached-but-idle child (f465b1f7)
  was correctly NOT busy. UptimeSeconds' basis verified live: agentd
  (pid 1) booted 22:15:35 — the epoch the heal reconstructs.
- **Leg 3 — the API's activeSess (the admission ledger).** Marked at
  admission; **the turn-events leg NEVER clears it** — the usagestream
  bridge (`SessionStatusWithInternal`) is publish-only. The clear paths
  are: send-failure rollbacks, session delete, admin force-abort, and
  the statusz heals. So the ledger converges to the pod's truth within
  one reconciler tick (60s) for present sessions, and — post-fix —
  ≤ grace + tick (~11 min) for absent phantoms. This is the resume
  nudge's honest freshness bound.
- **Leg 4 — turn events → display.** The ABI fold →
  `emitSessionStatus` → the phrase-keyed session.status events; the
  busy-snapshot handshake on subscribe (statusz compose or the
  presence flight). #2219 fixed the inverted chained-turn edges.
- **Leg 5 — the v3 presence table.** agentd's beat (~60s, observed
  live) writes `session_presence` rows with state/turnStartedAt.
  **Load-bearing finding: harness='pi' rows are DIAGNOSTIC-class —
  never authority** (pkg/board/presence.go §3.4; every consult filters
  on the class). On pi pods the v3 busy consult falls back to the
  statusz compose. The resume nudge CANNOT lean on session_presence
  for pi workspaces.
- **Leg 6 — the CRD per-session status.** The controller's deep-status
  poll (60s gate) REPLACEs `Status.Sessions` from statusz (absent
  sessions are dropped — the CRD leg has NO phantom class, only
  staleness); `ActiveSessions` = `sessions_active`. On an
  unhealthy/unready poll it keeps the stale rows (honest hold);
  suspend/terminate nil them. **Live:** the CRD reported 3 busy at
  01:08 while the fresher presence beat carried 2 mid_turn rows — the
  CRD lagged by minutes (0df85a12's turn had quieted at 01:05).
- **Leg 7 — restart behavior.** agentd/pod restart: the aggregator
  resets, UptimeSeconds resets (the heal's epoch); activeSess (Redis)
  SURVIVES → the phantom class (pre-fix: forever; post-fix: ~11 min).
  API roll: activeSess survives (30-min TTL, refreshed by SSE activity
  via `TouchActiveSessions`), #1732 re-arms gates, the presence watcher
  re-seeds silently. Suspend: `InvalidateAll` clears the ledger. The
  CRD holds the pre-restart projection until the pod answers the next
  deep-status poll (useful as a "what was active before" witness, with
  the unhealthy-hold caveat).

**The sign-off verdict (the exit criterion):** the activity status IS
load-bearing for the resume nudge, with these binding facts: (a) the
phantom-busy class is now bounded (this PR); (b) on pi pods the only
durable, authoritative "was active" witnesses are the API's activeSess
ledger (bounded-stale, Redis) and the CRD's pre-restart projection
(lagging, honest-hold) — NOT session_presence (diagnostic-class on pi);
(c) the ledger's staleness bound is one reconciler tick for present
sessions; the nudge should read the ledger + the fresh statusz and treat
"absent from a healthy, authoritative statusz" as settled-dead, exactly
as the heal now does.

### 3. Live incident replay (the OOM class, observed mid-audit)

At 01:05:55Z the pod wrote an `oom` agent-restart attribution
(`/sandbox-runtime/last-restart-reason.json.uid1000`) with 116/128 GB
used — the memory-pressure class that produced the original phantom
incident is ACTIVE on this pod right now; 0df85a12's turn went quiet at
01:05:06 and its child survived. This is the fix's real-world driver.

---

## Key Decisions

- **Admission is the anchor, not the turn event.** The API observes
  busy at admission (CheckAndAdd); the turn events leg is publish-only
  and cannot maintain the ledger (verified — no store writes there).
  Stamping at admission (and re-stamping on re-admission) makes the
  anchor the "last time the API believed this session mid-turn," which
  is exactly the question the heal asks.
- **A parallel Redis hash, not a zset conversion.** WRONGTYPE on live
  set keys during a rolling deploy (30-min TTL window) vs a new key
  name that old replicas never touch and pre-migration members read as
  unknown-and-kept. Fail direction: never clear on unreadable evidence.
- **Grace = 10 min** (between the 60s tick and the D6 15m alert window),
  sizing the boot/attach ordering gap, cross-replica stamp skew, and
  UptimeSeconds truncation. The residual race (re-admit into an
  uncleared phantom > grace old) is bounded by the tick and matches the
  existing TTL-drift tolerance.
- **Doc drift folded:** reconcileSessionState's Epic-63-V2 "wakes idle
  sessions with pending queue input" claim was stale (the duty moved to
  agentd's wake+alert, outbox_terminus.go) — corrected in this PR.

---

## Blockers

None for this story. `tsk-rich-quadrant-sweeps` (the resume nudge) is
now unblocked; its source-of-truth decision must account for the
pi-rows-are-diagnostic finding (filed as a follow-up).

---

## Review round 0 remediation (PR #2288, reviewer: github-actions)

Three findings, all remediated on this branch:

1. **test-integrity (merge-gating)** — the atomic-stamp pin's
   hash-exists assertion was a tautology (`Val()[:0]+"1"` can never
   fail). Fixed: the persisted field is now asserted against the
   DECODED stamp (`strconv.FormatInt(since.Unix(), 10)`), so a dropped
   or corrupted HSET fails the pin.
2. **test-integrity (merge-gating)** — the orphan-field pin left the
   active set empty, so the SMembers×HGetAll cross-join never executed
   (the `len(members)==0` early return fired first) — the claimed
   mechanism was unexercised and the realistic rolling-deploy orphan
   (a NON-empty set) unpinned. Fixed: the pin seeds a real member
   alongside the orphan and asserts the real member's stamp survives
   while the orphan is dropped.
3. **docs-truth (advisory)** — the worklog/PR body cited
   `TestReconcileSessionState_StatuszUnavailableNoOps` (the actual name
   is `_UnreachableStatuszNoOps`) and promised an `_UnknownAnchorKept`
   pin that did not exist (the handler's `since.IsZero()` guard was
   unreachable from both store read paths and unpinned). Fixed: names
   corrected AND the pin added for real — `zeroStampStore` (a
   delegating stub over the InMemory store that reads one entry's
   anchor as the zero time) drives the handler-level guard, so the
   unknown-keep contract cannot be silently deleted by a future store
   change.

The reviewer's CI note: the govulncheck red is pre-existing on main
(not diff-related) — no dependency bump folded into this PR; the
board already carries the lane-green story
(`tsk-tinted-wasabi-drills`, the Go 1.26.11 → 1.26.12 bump).

Post-review fold (criterion 4, the CRD divergence pin):
`TestCheckAgentHealth_DropsSessionsAbsentFromNewReport`
(controller/internal/workspace/health_enrichment_test.go) — the
phantom-drop pin: a session the pod's new report no longer carries
(the post-restart dead-turn shape) is DROPPED from `Status.Sessions`
on the next successful poll, and `ActiveSessions` follows the report.
That is the CRD leg's no-phantom property (lagging but never sticky) —
the divergence pin my audit's verdict rests on, alongside the existing
`_Unhealthy_DoesNotPopulateSessions` (the honest hold) and
`_EmptySessions_ClearsStatus` (the wholesale clear).

---

## Tests Run

- `go test ./api/internal/handlers/ -run "TestReconcileSessionState" -count=1` — ok
- `go test ./api/internal/handlers/ ./api/internal/services/wsstate/ -count=1` — ok (97s / 2.2s)
- Mutation matrix (4 mutations, each reddening its pin, then restored) — see above
- `go build ./api/...`, `go vet`, `gofmt -l api/` — clean
- Live: kubectl (read-only) — the CRD leg vs the live child fleet;
  the API logs' presence beats; the restart markers; pid 1's boot time

---

## Next Steps

- The resume-nudge story reads the audit verdict above; the follow-up
  stories filed on the board carry the findings beyond the known gap.
- The operator merges this PR; the heal needs an API deploy to take
  effect (the anchor hash backfills on first admission per workspace).

---

## Files Modified

- api/internal/handlers/proxy_events.go — the absent-entry heal, the
  shared clear discipline, the doc fix
- api/internal/handlers/proxy_connections.go — the
  activeSessionBusySince wrapper + the SetActiveSessionBusySinceForTest helper
- api/internal/services/wsstate/store.go — GetActiveSessionBusySince + anchor contract docs
- api/internal/services/wsstate/inmemory.go — anchor stamps in the map value + test helper
- api/internal/services/wsstate/redis.go — the parallel busy hash, script co-travel, the clock seam
- api/internal/handlers/proxy_reconcile_state_test.go — the heal pins
- api/internal/services/wsstate/inmemory_test.go, redis_test.go — the anchor pins
- controller/internal/workspace/health_enrichment_test.go — the CRD-leg phantom-drop pin
- CHANGELOG.md, worklogs/NNNN_*.md (this file)

---

## Final state (append-only, the close-out record)

- **Review: APPROVED on the final head (`c60a870fa`), zero open
  findings** — the round-0 remediation verified by the reviewer's own
  re-run ("All three prior findings verified fixed on this head"),
  and its own full-diff pass found nothing new.
- **CI: every lane green except `govulncheck`** — the pre-existing
  `GO-2026-7052` in `golang.org/x/net@v0.62.0` / the Go 1.26.11
  stdlib set, confirmed by the reviewer as "pre-existing, not
  diff-related" on both rounds; the board already carries the lane's
  fix story (`tsk-tinted-wasabi-drills`, the 1.26.11→1.26.12 bump).
  One `Test (-short)` flake (`TestIdleReap_DropsFleetToActiveSet`,
  cmd/workspace-agentd — a package this diff cannot reach,
  `go list -deps` verified) re-ran GREEN.
- **Board:** `tsk-savvy-sequoia-invokes` 5/5 criteria met with the
  verdict + evidence on the row; `tsk-viridian-magnet-snorts` 4/4 met
  with the PR link (its stage-close rides the engine's claim — the
  stage machine has no backlog→done edge; the row's evidence is
  complete). Follow-ups filed: `tsk-insular-pheasant-prosper` (the
  read contract), `tsk-rested-chevron-waits` (the dead-child busy
  cell + marker attribution drift).
