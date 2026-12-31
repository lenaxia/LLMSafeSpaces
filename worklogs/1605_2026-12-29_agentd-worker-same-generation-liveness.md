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

Option A (admit workers to ACTIVE on heartbeat/wait/move) was rejected.
The ACTIVE set is the turn-concurrency set (maxSessions admission, one
turn per opencode session). The reconcile's present-but-idle clear
evicts every session the pod reports idle. And a worker that stops
calling is exactly the case at issue.

Option B (chosen): the same-generation leg. The presence publisher
stamps the harness generation, meaning one run of the supervised child,
on every publication. The store writes `harness_generation` on rows and
on the channel. It renders `presence_channels.harness_generation_started_at`
in its own clock (write time minus the reported age, keeping the
earliest rendering per generation). The reconcile vouches a claim when
the session's row (any state but `dead`) carries the generation of the
workspace's current, fresh channel and that generation started at or
before the claim mint.

## Review r1: generation, not agentd process

The first round keyed the epoch on the agentd process. The review found
that this is the wrong boundary in both directions:

- An opencode respawn or workspace-container restart inside one agentd
  process fires `Reseed(GenerationChange)`. That re-publishes fresh
  non-dead rows for every historical session on the unchanged process
  epoch, so killed workers would be vouched forever.
- A sidecar-only restart would mint a new epoch and false-reap the live
  workers.

The generation now comes from where the child is observed:

- **Single-container mode:** a fresh id on every
  `managedProcess.onChildStarted`.
- **Sidecar mode:** the supervisor status poller derives the id from
  (supervisor boot id, child PID, restart epoch, `last_restart_at`) and
  uses `last_restart_at` as the start. A restarted sidecar therefore
  re-derives the same generation.

A stopped child, or a supervisor with no start time (the pi multi-child
supervisor, older binaries), publishes no generation, which is no
evidence (the pre-fix behavior). Scope note added to `spec/tla/README.md`
beside the #2699 note.

## Evidence

PG integration (`pkg/board/resume_reconcile_same_generation_integration_test.go`):

- An idle-but-alive worker is held, including across a sidecar-only
  restart, and reaped after a refresh.
- A child respawn under the same agentd instance reaps (the review's
  in-generation reseed pin).
- A dead row, stale channel, old publisher, other generation, or missing
  row all reap.
- The store columns round-trip.

Unit tests in `cmd/workspace-agentd` cover the sidecar derivation
(stable across a sidecar restart, new on respawn or container restart,
cleared on a stopped child) and the publisher's wire fields.
