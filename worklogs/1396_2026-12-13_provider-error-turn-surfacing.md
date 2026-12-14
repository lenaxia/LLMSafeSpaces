# Worklog 1387 — provider exhaustion surfaces as failed-with-reason turns; empty-turn breaker; workspace model health probe (tsk-warped-nectar-rushes)

**Worker**: pi agent (task tsk-warped-nectar-rushes, claim 3c6110f7-6caa-4e5d-88e7-aab3c455b5e3)
**Worktree**: /workspace/wt-provider-error-surface — branch `fix/provider-error-turn-surfacing` (from origin/main @ 0d575da0d)
**Story**: provider exhaustion must surface as failed turns, not empty ones — 429→turn-failure, empty-turn breaker, workspace model health probe

## The incident (the charter's evidence)

Worker sessions on glm-5.3-flash produced consecutive ZERO-PART assistant turns (four empty turns in
a row, sub-second, even answering lease nudges with blanks) while the agentd sidecar logs carried the
provider errors verbatim (`429 "No deployments available for selected model, Try again in 300
seconds. Passed model=glm-5.3-flash"`; earlier the relay's `429 FreeUsageLimitError`). The session
surface rendered the turns COMPLETED-empty: the board saw lease-quiet, the re-claim ladder burned
attempts, and four stories failed with empty failure overlays. Nothing was diagnosable from the
session/board surface; the responders diagnosed by hand (FLASH-READY/PROBE-READY probes).

## Deliverable 1 — turn failure with reason (harness-agnostic)

The transcript surface (`pkg/session.Message`) already carried a structured error shape
(`Error{Code, Message}`) — pi's `stopReason=error` entries map to it — but the incident's shape (zero
content blocks, clean stop reason, no error) translated into a clean completed-empty row. The fix is
ONE harness-agnostic classifier + repair at the translation surfaces:

- `pkg/session/turnfailure.go` (NEW): `IsZeroPartAssistant`, `AttachTurnFailure`, `TurnFailureReason`
  (verbatim when observed, else `ZeroPartTurnReason` "generation produced no content (empty assistant
  turn)"), `ErrCodeProviderError`/`ErrCodeAborted`. The rule is total: an assistant message with no
  parts NEVER renders as a clean completed turn; an existing error (including the user-abort marker)
  is never overwritten; tool-call turns have parts and are exempt.
- pi leg (`pkg/agent/pi/translate.go`): `translateAssistantMessage` applies the repair — the incident's
  silent shape (pi persisted `content=[]` with a clean stop) becomes failed-with-reason; pi's own
  `errorMessage` (the `stopReason=error` entries) rides verbatim. The live stream path inherits it
  (the final-message event is built by the same function).
- opencode leg (`pkg/agent/opencode/translate.go`): both wire generations apply it — the V1 history
  translation (`translateMessage`, the message-level `error` field riding verbatim) and the V2 store
  translation (`translateV2Message`).
- The session package's purity guard (`TestPackageSourceContainsNoAgentIdentifiers`) caught my first
  draft naming the harnesses in comments — the classifier stays harness-name-free by construction.

**Born-red (AC4a, verified):** reverting the two translation files on a temp worktree of 0d575da0d,
the pi pins fail 3/3 and the opencode pins 3/3 (the incident shape + the kinds matrix) — restored,
all green.

**Class-level pin (AC5):** parametrized over 429 capacity (the gateway's verbatim), 429 free-limit
(`FreeUsageLimitError`), 5xx, and mid-stream break, × both harnesses × both opencode wire generations
— every kind renders failed-with-reason; the verbatim rides wherever the harness recorded it, the
canonical reason covers the silent empty-completion shape.

## Deliverable 2 — the empty-turn circuit breaker

Detection is agentd-side (both harness folds — the only place turn part-counts and provider error
text are observable), parking is platform-side (the only place claims are arbitrable):

- `cmd/workspace-agentd/board_generation_breaker.go` (NEW): the shared breaker. Both legs feed
  `observeAssistantTurn(session, parts, providerErr)`; the streak of zero-part assistant turns is
  per-session; crossing N fires ONE report per episode. `parts < 0` is an error-text-only observation
  (pi's auto-retry events carry the verbatim with no message boundary) — it refreshes the captured
  cause without touching the streak. A parts-bearing turn resets and re-arms; a failed report re-arms
  (at-least-once; the platform side is idempotent per claim episode). Threshold
  `LLMSAFESPACES_BOARD_EMPTYTURNBREAKERTHRESHOLD` (default 3, the AC's default; <1 disables — the
  test lever). expvars `board_generation_breaker_{trips,report_failures}_total`.
- pi leg: `pi_state.go`'s fold decodes the assistant message's content block count + `errorMessage`
  (and the auto-retry events' `errorMessage`) on the aggregator cell; `ApplyEvent` feeds the observer
  outside the lock. `pi_supervisor.go` installs it beside the turn-end observer.
- opencode leg: the sessionstate authority — `sessionRecord` gains `turnParts`/`turnLastError`;
  `accountPresenceEventLocked` counts harness-attested PART_START events (any part type — a tool-call
  turn is NOT zero-part; START is once per part so replacement snapshots never double-count; an
  under-count is the safe direction) and captures EVENT_TYPE_ERROR's message verbatim;
  `accountPresenceLocked` resets both at the busy false→true edge; `applyHarnessEventLocked` reports
  at the busy→idle transition (the same emission-site rule as the board turn-end — harness-attested
  transitions only) via `Config.GenerationBreaker`.
- Transport: `Client.BoardGenerationUnhealthy` (pkg/agent/opencode/loopback.go) →
  `POST /internal/v1/automation/board/generation-health` (pod identity, the presence seam's posture —
  SA token resolved per call, workspace stamped server-side).
- Platform arm: `api/internal/handlers/board_generation_health_endpoint.go` (route beside presence;
  the store-unwired shape answers 503 loudly) + `pkg/board/generation_health.go`: the assignee's
  claimed row (workspace-scoped, `stage='in_progress'`, live claim token, not paused, not pending,
  not an event-wait) parks as `pending_input=true` origin `provider_unhealthy` (migration 000066
  extends the origin vocabulary; helm/migrations mirrored) with the typed condition —
  `provider/generation unhealthy: <verbatim>` — as wait_reason. **Attempts stop burning**: a
  pending_input row suspends the claim lifecycle (depose refuses, the re-claim ladder finds no
  candidate) — the incident's burn loop is structurally closed. The audit event
  (`generation_unhealthy`) is deterministic per claim episode (task + claim token, ON CONFLICT no-op);
  the row UPDATE is guarded on the same claim token, so a report that lands after a re-claim can
  never park the NEW episode with the OLD verdict. board_health's waiting section renders the row
  (wait_on 'user', the cause) and `pending_input_by_origin` counts the origin — the escalation is
  loud on the panel the orchestrator already reads.

**Pins (AC4b):** the breaker's decision pins (PG-free:
`cmd/workspace-agentd/board_generation_breaker_test.go` — trip at 3 with the verbatim cause, reset on
parts, once-per-episode, report-failure re-fire, session independence, disable, env threshold) and
the board arm's SQL pins (`pkg/board/generation_health_integration_test.go`, BoardSuite/CI — parking,
verbatim wait_reason, no-candidate no-op, wire refusals, canonical-cause fallback, waiting-section
render + origin count). New-surface red on pre-fix main: the pin files reference undefined symbols
(`GenerationUnhealthySink`, `board.NewGenerationStore` — demonstrated on a temp worktree of 0d575da0d).

## Deliverable 3 — the workspace model health probe

- Board seam (`pkg/board/model_probe.go` NEW): `HealthDefaultModel {id, status, last_probe, detail}`,
  the closed status vocabulary (`healthy | 429 | unresolvable`), the `ModelProbeSource` read seam +
  `WithModelProbeSource` Option (nil = the line is ABSENT — the EventChannel/PresenceChannel/AskOutbox
  posture for optional lines, never a zero-valued fake). Both health projections attach it.
- Prober (`api/internal/app/board_model_probe.go` NEW): a control-plane synthetic generation — ONE
  token (`max_tokens: 1`, "ping") of the workspace default model on a ticker (60s default, 10s floor;
  15s timeout), the verdict cached; the health read serves the cache (NO I/O inside a board read).
  Classification: 200-with-completion → healthy; 429 → `429` with the provider's text verbatim in
  detail (the OpenAI error shape first, else the raw body); everything else — including a 200 WITHOUT
  a completion body (the empty-completion class the incident rode on) — → `unresolvable`. The model
  resolves from config (`modelProbe.model`) else `SELECT DISTINCT default_model FROM workspaces`
  (bounded at 4; several defaults → the worst-of aggregate, the per-model breakdown in detail; the
  worst ordering: unresolvable > 429 > healthy — a dead surface outranks a busy one). expvars
  `board_model_probe_{runs,429s,unresolvables,healthy,model_resolves,model_resolve_errors}_total`.
  Config `modelProbe` (default OFF — no surprise outbound calls; `LLMSAFESPACES_MODELPROBE_*` env
  knobs with the override parity pin; helm values + api-deployment mirror).

**Placement assumption (stated, then validated):** the charter's "controller-side" clause reads as
CONTROL-PLANE-side, not the `controller/` K8s operator: the API is the service that serves
board_health and already makes outbound provider calls (the imagefactory explainer precedent, the
same OpenAI-compatible completion shape), while the controller binary has no board-store path and no
completion credentials — a controller→API handoff would add infrastructure for the same verdict.
What "controller-side" MUST exclude is the worker pod/harness — and the prober observes the
generation path from outside, which is the point. Recorded here per Rule 7; the assumption's
validation is architectural (no controller→board write path exists to reuse).

## Gates

- `make fmt-check` green; `go vet ./...` clean (exit 0); `go build ./...` clean.
- Green locally: pkg/session, pkg/agent/pi, pkg/agent/opencode (full suite), pkg/board (unit),
  cmd/workspace-agentd (my touchpoints: PiState/BoardTurnEnd/GenerationBreaker/Authority subsets),
  api/internal/app, api/internal/config, api/internal/handlers (incl. the route-parity pin —
  updated for the new route, the suite-parity guard did its job).
- PG integration suites (BoardSuite, `-tags integration`) skip locally (no PG server binaries in the
  sandbox — the standing posture); they run in CI.
- PRE-EXISTING environmental failures (verified on a temp worktree of pristine 0d575da0d, NOT caused
  by this branch): the pi_spawn_env_2245 / TestSupervisePiSubprocess family fails in this sandbox —
  the pod's real environment (GH_TOKEN etc.) leaks into the spawned child's env and the subprocess
  shutdown tests hit sandbox slowness timeouts. Untouched by this branch; flagging for the reviewer.

## Files

`pkg/session/turnfailure.go` (NEW) + test; `pkg/agent/pi/translate.go` + `turnfailure_pins_test.go`
(NEW); `pkg/agent/opencode/translate.go` + `turnfailure_pins_test.go` (NEW);
`cmd/workspace-agentd/{board_generation_breaker.go,board_generation_breaker_test.go} (NEW),
pi_state.go, pi_supervisor.go, sessionstate_wiring.go`;
`cmd/workspace-agentd/sessionstate/{authority.go,presence.go,projection.go,board_turn_end.go}`;
`pkg/agent/opencode/loopback.go`; `api/internal/handlers/{board_generation_health_endpoint.go (NEW),
pod_automation.go,board_parity_test.go}`; `api/internal/server/router.go`;
`pkg/board/{generation_health.go,model_probe.go} (NEW), board.go, rows.go, service.go, reads.go`;
`pkg/board/{generation_health_integration_test.go,model_probe_integration_test.go} (NEW)`;
`api/migrations/000066_provider_unhealthy_origin.{up,down}.sql` (NEW) + helm/migrations mirrors;
`api/internal/app/{board_model_probe.go,board_model_probe_test.go} (NEW), app.go`;
`api/internal/config/{config.go,config_test.go}`; `helm/{values.yaml,templates/api-deployment.yaml}`;
`CHANGELOG.md`, `COORDINATE.md`, this worklog.

**Handoff**: PR opened for review — never self-merge.
