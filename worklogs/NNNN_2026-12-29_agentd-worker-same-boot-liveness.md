# Worklog: the liveness source for agentd-spawned board workers

Task `tsk-olive-drifter-verifies`, found while root-causing the 0.44.81
reaps (cluster side).

## Problem

The chain reconcile (`pkg/board/resume_reconcile.go`) reaps a live
claim whose session shows no live-process evidence. Its evidence legs
were a fresh `mid_turn`/`suspended_ask` presence row or membership in
the wsstate ACTIVE set. ACTIVE admission happens only on the user proxy
path (`api/internal/handlers/proxy_connections.go`
`checkAndAddActiveSession`), so agentd-spawned workers are never in it
once idle, in either agentd mode. #2699 covered the event-wait case; a
worker idle without a declared wait was reaped after the 5m grace.

## Decision

Option A (admit workers to ACTIVE on heartbeat/wait/move) was rejected:
the ACTIVE set is the turn-concurrency set (maxSessions admission; one
turn per opencode session), the reconcile's present-but-idle clear evicts
every session the pod reports idle, and a worker that stops calling is
exactly the case at issue.

Option B (chosen): the same-boot leg. agentd stamps every presence
publication with a per-process `bootId` and its `uptimeSeconds`; the
store writes `agentd_boot_id` on rows and channel and renders
`presence_channels.agentd_booted_at` in its own clock (write time minus
uptime, earliest rendering kept per boot). The reconcile vouches a claim
when the session's row (any state but `dead`) carries the boot id of the
workspace's current, fresh channel and that boot is at or before the
claim mint. Idle rows publish once and age, so the ongoing attestation
is the channel beat, not the row. A refresh-killed worker is still
reaped: the new agentd's boot postdates the mint, so the reseed's fresh
idle rows never qualify. A publisher without the fields writes NULL (no
evidence: the pre-fix behavior).

## Evidence

PG integration (`pkg/board/resume_reconcile_same_boot_integration_test.go`,
both suites): idle-but-alive held then reaped after a refresh on the same
row; dead row / stale channel / old publisher / other boot / no row all
reap; store column round-trip. Born-red: with the leg disabled the hold
assertion fails. Existing `TestResumeReconcile_*` and presence/ladder pins
stay green.
