# Worklog: In-flight stall watchdog (#2761)

**Date:** 2026-12-31
**Session:** tsk-sappy-viperfish-folds — a wedged in-flight turn starved the delivery queue; the #2045 supervisor could not see it
**Status:** Complete

---

## Objective

Implement issue #2761's five fixes: an agentd in-flight stall watchdog (event
silence), a blocked-delivery starvation signal, `/queue` observability with a
stuck-turn banner, delivery retry visibility with a dead-letter cap, and
instrumentation (metrics + alert). TLA+ stall → recovery liveness with a
must-fail NEG.

---

## Work Completed

### agentd: the in-flight stall watchdog (`sessionstate/inflight_watchdog.go`)

- Lives in the session-state authority, so both harness legs (pi RPC child,
  opencode stream) feed it through the same `Ingest` boundary.
- Per session: `lastFrameAt` (already stamped on every harness event), new
  `turnStartedAt` (busy rising edge) and `lastProgressAt` (any harness event
  except SESSION_STATUS/SESSION_UPDATED — status heartbeats are not progress).
- Signals: `event_silence` (silence > bound, default 10m) and
  `blocked_starvation` (oldest LEDGERED delivery on the session, aged from the
  entry's first ledger stamp, > bound AND no progress for the stall bound).
  Exemptions: a pending ask (waits on the user), a tool with a declared
  deadline still ahead; an undeclared tool stretches the bound ×3.
- Ladder (interrupt first, `SYSTEM_STUCK_INPUT` through the Actor, the user
  Stop's own path): abort ≤3 attempts; still wedged `InFlightAbortGrace` (2m)
  after a landed abort, or every abort failed → `Escalate`, which the wiring
  hands to `admissionWatch.requestStallRestart` (the #2045 fire trigger and
  its 30-minute storm guard). Re-escalation spaced 30m per episode.
- Stop latch: the watchdog never prompts; every landed abort and every
  escalation stamps the session's stop hold (`stampSystemStopLocked`), so the
  #1732 auto-resume (both harnesses consult `UserStopHold`) does not re-prompt
  the wedged turn. A user's recent stop keeps its attribution.
- `runSessionStateWatchdog` runs the pass each reconcile tick
  (`inflight_watchdog_wiring.go`), exporting the metrics.
- statusz gains `turn_stalls` (both legs) — the API's source for
  `turnStartedAt` and the blocking reason.

### API: `/queue` observability + dead-letter (`outbox.go`, `proxy_queue_stall.go`)

- Entry persists `FirstAttemptAt`, `BlockedPasses`, `DeadLetter`,
  `DeadLetterReason`. Every pass that ends without completion bumps
  `BlockedPasses`. Caps: MaxAttempts, MaxTransientFailures, and new
  `MaxBlockedAge` (1h since the first attempt). At a cap: parked as error with
  the marker when the ledger does not hold it; when the ledger still holds it
  (agentd owns admission — the #1316 park guard), marked in place and left
  with the pod (never re-POSTed: exactly-once with #2745's guarantees).
  `SetOnDeadLetter` → SSE `queue.update dead_letter` + `message_dead_letter`
  session alert. Retry clears the marker and counters.
- `/queue` adds `blockedSince`, `turnStartedAt`, `blockedReason`,
  `transientFails`, `blockedPasses`, `maxAttempts`, `maxTransientFailures`,
  `nextAttemptAt`, `deadLetter`, `deadLetterReason`. Statusz is read only when
  an entry is blocked, cached 5s per workspace.

### Frontend

- `QueueSection` banner "Turn stuck since T — Stop?" (turn_stalled, or blocked
  ≥10m); its Stop is a stop-only handler (`stopTurn` in ChatPage — the main
  Stop still clears the queue). Retry counters / countdown on pills; dead-letter
  markers (including held entries, which now display despite `delivering`).

### Instrumentation

- `llmsafespaces_inflight_event_silence_seconds{workspace_id}`,
  `llmsafespaces_inflight_oldest_blocked_delivery_seconds{workspace_id}`,
  `llmsafespaces_turn_inflight_duration_seconds`,
  `llmsafespaces_inflight_wedge_suspects_total{signal}`,
  `..._aborts_total{outcome}`, `..._escalations_total`,
  `llmsafespaces_outbox_dead_letters_total`. Alert
  `LLMSafeSpacesQueueStarvedBehindTurn` (blocked > 20m for 5m) with a promtool
  scenario; operator docs updated.

### TLA+ (`spec/tla/InFlightStall.tla`)

- New model (TurnLifecycle.tla does not model blocked deliveries): `QueueDrains`
  liveness + `NeverResumeStoppedTurn`; NEGs `NEG_NoStallWatchdog` (the issue's
  must-fail: no watchdog ⇒ starvation), `NEG_SilenceOnly` (heartbeat wedge),
  `NEG_WatchdogStopNoHold`. The model found the escalation-must-re-stamp-the-hold
  gap (a send between the abort and the restart cleared the hold) — fixed in code.

---

## Key Decisions

- Starvation requires "no progress" as well as the blocked age: a healthy long
  turn streaming parts with a message queued behind it must not be aborted.
- Reused `INTERRUPT_REASON_SYSTEM_STUCK_INPUT` (agentd-internal, refused over
  Act) instead of a new ABI enum value (the ABI is frozen; regen not warranted).
- Reused the restart reason `prompt_path_wedge` and the canary's storm guard:
  the issue asks for the #2045 ladder, and one restart budget per workspace
  across both detectors is the safe shape.
- Assumption (validated by `TestInFlightWatchdog_SilentTurn_AbortsAndTheQueueDrains`):
  after an abort ends the turn, a held LEDGERED row re-drives and admits (the
  driver's held loop).

---

## Blockers

None.

---

## Tests Run

- `go test ./cmd/workspace-agentd/sessionstate/` — pass (incl. 9 new watchdog tests, -race on the new ones)
- `go test ./cmd/workspace-agentd/ -run 'InFlightWatchdogPass|RequestStallRestart'` — pass
- `go test ./api/internal/services/outbox/` and `./api/internal/handlers/ -run 'ListQueue|Outbox'` — pass
- `go test ./helm/` with promtool 3.4.1 — pass (TestPromtoolRules ran)
- `npx vitest run` (hook, chat components, ChatPage) — pass; `tsc --noEmit`, eslint — clean
- `spec/tla/run-tlc-lane.sh` — MC_InFlightStall 1,964 distinct, the 3 NEGs fail as pinned

---

## Next Steps

- After rollout, watch `llmsafespaces_inflight_wedge_suspects_total` for false
  positives on long quiet tools; tune `LLMSAFESPACES_INFLIGHT_STALL_BOUND`.

---

## Files Modified

- cmd/workspace-agentd/sessionstate/{inflight_watchdog.go,inflight_watchdog_test.go,authority.go,projection.go,board_turn_end.go,ledger.go,stop_intent.go,actions.go}
- cmd/workspace-agentd/{inflight_watchdog_wiring.go,inflight_watchdog_wiring_test.go,admission_watch.go,sessionstate_metrics.go,server.go,sidecar_pi.go}
- pkg/agentd/types.go
- api/internal/services/outbox/{outbox.go,parked_sweeper.go,dead_letter_test.go}
- api/internal/handlers/{proxy_queue_stall.go,proxy_queue_stall_test.go,proxy_handlers.go,proxy_lifecycle.go}
- frontend/src/{api/messages.ts,api/types.ts,hooks/useMessageQueue.ts,hooks/useMessageQueue.test.ts,components/chat/QueueSection.tsx,components/chat/QueueSection.test.tsx,components/chat/ChatView.tsx,pages/ChatPage.tsx,pages/ChatPage.queue.test.tsx}
- helm/{templates/prometheus-rules.yaml,tests/alerts_promtool_test.yaml,chart_test.go}
- spec/tla/{InFlightStall.tla,MC_InFlightStall.cfg,NEG_NoStallWatchdog.cfg,NEG_SilenceOnly.cfg,NEG_WatchdogStopNoHold.cfg,models.tsv,negatives.tsv,README.md}
- docs/operator/monitoring.md, CHANGELOG.md
