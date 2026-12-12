# Worklog NNNN — the busy-state convergence passes: boot-epoch reconcile + periodic sync (tsk-sober-column-masks)

**Worker**: the convergence story's claim worker (platform session, claim 028eb864…)
**Worktree**: /workspace/lls-adis-6 — branch `adis/state-converge` (from origin/main @ 71bf6764f)
**Story**: tsk-sober-column-masks — the owner directive of 2026-12-12: an OOM kill must result
in status getting reset — no residual activity, regardless of restart path.

## The shape of the work

The 2026-12-12 OOM restart left previously-active sessions showing residual busy. #2288's
heal (v0.44.42) made the residue window structural: the absent-entry pass clears only
anchors that predate the pod's boot by MORE than the 10-minute attach grace, and its cutoff
is FIXED (`podBoot - 10m` never re-arms as the pod ages) — so:

- an entry anchored INSIDE the 10m window before a restart (a turn that was mid-flight
  when the pod died) is **never** cleared by the absent pass — it latches until the Redis
  TTL (which a watching user keeps alive) — the residue the owner reported;
- an entry admitted on a steady boot whose settle event never reached the API (the
  settle-lost phantom) is kept **forever** by the absent pass (its post-boot anchor is
  always after the fixed cutoff);
- and there was no epoch memory anywhere: nothing observed a boot flip as a flip.

Two passes close both, in `api/internal/handlers`:

| Pass | Where | What |
|---|---|---|
| BOOT/RECONNECT RECONCILE | `proxy_state_converge.go` — `observePodBootEpoch` + `convergeOnBootEpoch`, wired into `reconcileSessionState` and push-triggered from `onAgentRestart` | every AUTHORITATIVE statusz report the reconciler processes is compared against the workspace's recorded agentd boot epoch (wsstate-backed, Redis in production — survives API-replica restarts) (`UptimeSeconds` — the same epoch the heal compares against; a same-process uptime is monotone, so a decrease beyond a 2s jitter floor is a NEW process). On the flip, entries whose anchor predates the NEW boot are re-derived from the LIVE report — busy only if the session's process is present in the current statusz cell set, otherwise cleared through `clearStaleActiveSession`. |
| PERIODIC SYNC | the report-age arm of `healAbsentActiveSessions` (`proxy_events.go`) + the configurable reconciler tick | a POST-boot anchor that has aged past the attach grace relative to the report's observation time also clears — the settle-lost class. The tick is env-configurable (`LSS_STATE_RECONCILE_INTERVAL`, default 60s, floor 1s), so a stalled event pipeline's residue is bounded to one interval. |

## Decisions worth keeping

- **The boot grace shrinks 10m → 2m, and only for a PROVEN flip.** The epoch flip itself
  proves the busy flip predates the new boot; the residual risks the window absorbs are the
  outbox-redelivery attach gap (seconds) and cross-replica clock skew on the anchor stamp
  (seconds). The pinned #2288 boot-window posture is UNCHANGED for the epoch-steady
  periodic pass — an anchor 5m before a boot with no observed flip still keeps (the
  existing `TestReconcileSessionState_BootWindowFreshKept` pin holds verbatim); only a
  monotone uptime going backwards earns the shrink.
- **Auto-resume safety is structural, not grace-dependent.** A cleared entry that the
  resumed turn re-admits RE-ANCHORS (the store's re-stamp discipline —
  `CheckAndAddActiveSession`), and a live resumed turn is present in the new boot's cell
  set, so the boot pass re-derives it busy and never flips it idle. Pinned by
  `TestBootEpochConverge_ClearedEntryReAdmitsAndReAnchors` and
  `TestBootEpochConverge_LiveResumedTurnStaysBusy`.
- **The epoch memory is wsstate-backed (round-1 review), not per-replica.** A per-replica
  map loses the flip when the API replica itself restarts across a workspace-pod OOM — the
  fresh replica would baseline on the new boot and the in-grace pre-boot anchor would latch
  with no convergence path. The epoch lives in the store (Redis: `ws:{id}:boote`, 24h TTL —
  comfortably longer than the 30-minute busy-entry TTL it serves), so a fresh replica reads
  the pre-restart epoch and still observes the flip. The pass is idempotent (clearing a
  cleared entry no-ops, the double idle publication is transition-keyed downstream). The
  honest residual: no recorded epoch AT ALL (24h TTL expiry, or a workspace's first
  observation) baselines, and an in-grace pre-boot anchor then converges only through the
  busy hash's own 30-minute TTL — bounded, never worse than the pre-fix behavior.
- **A guarded report must not consume the flip (round-1 review).** The epoch observation is
  gated on AUTHORITATIVE reports (healthy + sessions_ok): a guarded post-restart report
  (unhealthy pod, failed listing) neither runs the pass nor records the new uptime — the
  flip stays pending for the first authoritative report. The pre-remediation shape stored
  the epoch unconditionally, so an unhealthy first read consumed the flip and the healthy
  follow-up saw only a monotone increase — the entry latched (the reviewer's
  `guarded-flip-consumes-epoch` finding).
- **Push + pull.** `onAgentRestart` (the controller-mirrored supervisor restart, #1760)
  now triggers the statusz fetch + converge IMMEDIATELY; the reconciler tick (≤ one
  interval) is the backstop that covers OOM container kills and every other restart path
  the supervisor stamp misses. The epoch comparison inside the pass is the truth — the
  callback only pulls the observation forward.
- **No second clear path.** Both passes route through `clearStaleActiveSession` (remove +
  `session.status=idle` publication, #786 user-stream copy, #1817 phrase keying).

## Verification

- Born-red first: the new pins were run against a no-op stub of the new surface —
  `TestBootEpochConverge_OOMRestartClearsPreBootPhantom` (red: the entry persisted),
  `TestPeriodicSync_SettleLostPhantomClearsOnReportAge` (red: kept forever),
  `TestPeriodicSync_TickerConvergesWithPipelineSilent` (red: no convergence),
  `TestOnAgentRestart_TriggersImmediateBootConverge` (red: toast only),
  `TestBootEpochConverge_ClearedEntryReAdmitsAndReAnchors` (red at its precondition). The
  guard pins (live resumed turn stays busy, guarded reports no-op, fresh episode held by
  grace) were green before and after — they pin what must NOT change.
- `go test ./api/...` green; `go test -race -short ./api/internal/handlers/` green;
  `gofmt`/`goimports` clean; `golangci-lint run` (full repo) 0 issues; `go build ./...` ok.
- govulncheck: GO-2026-7052 is the documented fleet-wide environmental red — not chased.
