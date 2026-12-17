# Worklog: the zombie sweep's 2.x arms (#2392)

Task origin: the owner's 2026-12-17 "workers randomly stopping" report
plus the live evidence gathered during the v0.44.51 roll — both
sprint-board workspaces (0dd65cac, 22d17882) logging the sweep abort
~3×/min since the oc 2.4.5 upgrade. Issue #2392 carries the filing.

## The finding (live, then code)

The live shape: `zombie sweep: session list unread — sweep aborted`,
`GET /session: decode: invalid character '<'` — while the same agentd
logs record `opencode server generation resolved: 2.x HttpApi`. The
oc 2.4.5 server's SPA catch-all answers the dead V1 routes with 200 +
an HTML page, so the sweep's strict-JSON decode fails and the sweep
aborts (correctly fail-safe) — **but it never succeeds, ever**, so the
stranded-busy repair net is fully dead on the 2.x fleet. Workers that
lose a turn mid-flight (tear/429/churn) strand busy and NOTHING
converges them until a pod recreation runs the boot-time reconcile —
exactly the "randomly stopping" symptom, and the B0-never-silence
class the REV-2 contract enumerates, realized by the repair net
itself.

Code truth: `listAllSessions` (harness_zombie_sweep.go) called raw
`doRequest("/session?limit=…")` — re-implementing the harness read and
losing the generation arm `OpenCodeClient.ListSessions` already had.
`GetSessionStatuses` (client.go) had the same latent gap (its 2.x twin
`GetSessionActiveMap` existed; direct callers — compact.go's busy
gate, the MCP registry reads — never dispatched).

## The fix (two arms, the V1 paths byte-identical)

1. `listAllSessions` → `listAllSessionsV2` on a 2.x-pinned client:
   the cursor-paginated `GET /api/session` walk over the `{data,
   cursor}` envelope — an EMPTY `cursor.next` is the observable
   exhaustion signal (V1's silent cap is what the limit-growth
   discipline works around); bounded by the same
   `zombieSweepSessionListCap` discipline (a never-ending cursor
   stops at the cap, surplus rides the next interval).
2. `GetSessionStatuses` → `getSessionStatusesV2` = the active map
   (`GET /api/session/active`) rendered in the registry's one-vocabulary
   shape (`GetSessionActiveMap`'s presence→busy mapping — every
   `sessionStatusSaysBusy`/`reachedTurnlessVerdict` consumer keeps one
   vocabulary; the richer five-value distinctions re-derive from
   `session.execution.*` events).

## The pins (born-red verified both directions)

- `TestZombieSweepV2ListWalksTheCursorEnvelope` — the LIVE shape: V1
  routes serving 200+HTML (the exact production decode error), the
  client pinned 2.x, the list answering in cursor pages. Before the
  fix: FAIL (the sweep aborts — the repair net dead). After: the walk
  pages the envelope to exhaustion, the V1 routes are never touched,
  the turnless zombie settles, the live session is never written.
- `TestZombieSweepV2ListUnreadAborts` — the abort semantic on the NEW
  arm: an ambiguous 2.x list read (200 + HTML, the live failure shape)
  aborts the sweep, never manufactures writes off a half-read store
  (#1310's lesson, generation-neutrally).

## Verification

- The sweep/client/compact/tracker families green.
- The full `cmd/workspace-agentd` suite green (the background run in
  the PR's CI carries the authoritative record).
