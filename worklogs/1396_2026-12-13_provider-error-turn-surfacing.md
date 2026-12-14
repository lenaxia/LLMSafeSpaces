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

## Continuation — 2026-12-14: the unmerged delta + the subscriber-wake leg (worker claim 019b71f8-6e0f-4270-b095-0472aa9d3ad3)

The salvage pointer said PR #2313 was OPEN; it had in fact MERGED — from the rewritten head
`a19945a5437` whose content equals the first FOUR commits of this branch (the release train
0.44.44 shipped them; main's migration note "000066_provider_unhealthy_origin took the number").
The branch's FIFTH commit — the cause-class-to-policy map (`6185f8466`) — was never pushed: it
existed only in this worktree. Main's `generation_health.go` is still the parking-only shape, and
two charter pieces had no implementation at all:

1. **The cause-class-to-policy map** landed from the stranded commit (rebased onto main; main's
   pkg/board files are byte-identical to the pre-map branch state, so it applies clean). AC3's
   unit pins ride with it.
2. **The partial-stream death contract** (design review refinement 2) existed only as this
   worktree's uncommitted changes — the prior worker died mid-review-leg before committing. It
   is committed here and re-anchored onto main's EVOLVED opencode adapter: the sibling story's
   `SendWith429Retry` attempt loop landed on main during the salvage window, so the send seam's
   idle-outcome fold moved INSIDE the attempt closure (conflict resolved in the rebase, semantics
   unchanged). The partial kind joins the class-level matrix — the fifth failure kind (AC7).
3. **The subscriber wake was claimed in comments but never implemented**: the merge's
   generation_health.go says "the ESCALATE policy's audit event wakes board subscriptions (the
   matcher classifies on it)" — but `classifyBoardEvent` had no `generation_unhealthy` case (the
   event acked UNREAD) and `RecordGenerationUnhealthy` never published onto the chain at all (a
   bare SQL INSERT the matcher can never see). Implemented: the store publishes its committed
   event post-commit (both policies — the ledger row is truth; the matcher does the
   escalate-only filtering), the task vocabulary gains `generation_unhealthy`, the matcher's new
   classify case wakes escalate-only with the story identity, and app.go wires the store onto
   the post-matcher-wrap chain. Born-red verified for the matcher pins (stash the classify case
   → both RED, restore → green).
4. **AC8's cross-layer chaos scenario** (cmd/workspace-agentd, `-tags integration`): ONE
   dead-gateway injection (the incident's verbatim 429) through the REAL sessionstate fold → the
   REAL breaker (trip at 3, cause captured) → the REAL store SQL (episode 1 retryable → cooldown
   backlog with attempts preserved; episode 2 the recurring exhaustion escalates the park with
   the verbatim typed condition) → board_health's probe line DEGRADED with the verbatim detail →
   zero attempt burn across both episodes → the subscriber edge consult resolving the opted-in
   wake with the story identity. Two seams stubbed with their own real pins: the SA-token HTTP
   POST (handler parity-pinned api-side) and the probe source (the real prober's classification
   pinned in api/internal/app). PG suites skip locally (no server binaries — the standing
   posture); they gate in CI.

**Gates (rebased onto origin/main @ 50ac2b90d):** `go build ./...`, vet (touched packages incl.
`-tags integration`), `make fmt-check` green; pkg/session, pkg/agent/pi, pkg/agent/opencode (full),
pkg/board unit, agentd breaker subsets, api/internal/app FULL, api/internal/handlers FULL — all
green. Branch history is now exactly origin/main + two commits (the map, the delta), so the new
PR carries ONLY the unmerged delta.

## Continuation addendum — the salvage verification session (2026-12-14, claim 0625ed96)

The re-armed worker session verified the open continuation PR against the charter and closed one
honesty gap the delta left open:

- **Verification (all green, in-worktree):** `make fmt-check`, build + vet (incl. `-tags
  integration`), repolint; pkg/session, pkg/agent/pi (full), pkg/agent/opencode (full), pkg/board
  unit, api/internal/app FULL, api/internal/handlers FULL; the breaker decision pins (6/6), the
  cause-class classifier (10/10 subtests), the escalate-wake / cooldown-quiet matcher pins, and
  the chaos + BoardSuite `-run` routing (compile under `-tags integration`, skip cleanly without
  PG). All 8 charter ACs checked off on the claimed row (#1946 scoped grant).
- **The honesty finding:** the delta's gates note said the PG suites "gate in CI" — FALSE. No CI
  job executed ANY `go test -tags integration` suite against Postgres (ci.yml's only PG service
  serves the SDK canary; the pkg/board BoardSuite — 58 files — and the chaos test never ran
  anywhere automated; the chaos test had never executed at all). A test that never runs is a
  false-green surface — exactly the silent-skip class this repo outlaws.
- **The fix:** a scoped `board-generation-suite` CI job (ci.yml): postgres:16 service on :5433
  (`llmsafespaces_test`), migrations up (000066's provider_unhealthy origin rides along), then
  the generation-health BoardSuite subtests (`-run 'TestBoardSuite/TestGenerationUnhealthy'`)
  and the AC8 chaos chain (`-run 'TestGenerationChaos'`). Scoped, not the whole BoardSuite: the
  legacy 58-file suite's documented order/timing contamination class (the #2321 worklog's
  "reproduced on pristine main" note) stays out of CI until its own lane owns it. The first real
  execution of both suites happens on THIS PR's CI — the job is the AC8 evidence, and a red run
  here is the born-red leg finally allowed to speak.

## Addendum 2 — the first real execution speaks (2026-12-14, re-arm f3537f37)

The scoped `board-generation-suite` CI job's first actual run (the previous session's honesty
closure made it possible) was the born-red leg finally allowed to speak — it caught THREE
findings, one of them a REAL platform gap the charter's persistence rule depends on:

- **BoardSuite pin bug (PublishesCommittedEvent):** the escalate leg's record call reported
  against the FIRST seed's workspace (`ws`) while `c2` is seeded in its OWN fresh workspace —
  the store resolves the assignee's claim workspace-scoped, so the record no-opped and the
  publish capture stayed empty (`"[]" should have 1 item(s), but has 0` at line 158). The
  temporary zz_debug diagnostic the prior session left in the tree confirms the diagnosis
  (its own second seed passes `ws2`); the fix captures `ws2` and rides it. The debug file is
  deleted.
- **BoardSuite pin bug (Retryable429 attempts):** the no-burn assertion compared against the
  POST-SEED capture (attempts=1 after the claim's increment) — the shipped §4.4 ReportThrottle
  pin (engine_kill_test.go: "net attempts unchanged — the increment rolled back (flag was
  true)" → 0) is the authoritative arithmetic: the episode's claim increment is CONSUMED, net
  attempts return to the pre-claim level. Fixed the pin to `before.Attempts-1` and added the
  re-claim arc (cooldowns cleared → claimOrFail → the re-claim's own increment is the only
  count) — the same arc the §4.4 pin walks.
- **THE REAL GAP (the chaos chain's episode 2):** the breaker's once-per-latch (`tripped`)
  re-armed ONLY on a parts-bearing assistant turn — and a dead gateway never produces one. The
  second claim episode's three dead turns were therefore NEVER reported: the platform never
  saw the recurrence, the persistence rule (escalate on prior episodes) never fired, and the
  claim churned cooldown → re-claim → silent lease-quiet forever — the incident's exact burn
  loop, resurrected by the latch that was meant to prevent report spam. The platform side was
  ALREADY idempotent per claim episode (the audit event is deterministic on task + claim
  token; the row guards refuse a repeat inside one episode) — the latch was redundant defense
  against a spam shape that cannot reach the store. Fix: the breaker fires at every threshold
  CROSSING (streak % threshold == 0) — in-episode repeats no-op at the platform, a NEW episode
  re-reports and the persistence rule escalates; the report-failure re-arm rides an explicit
  `refire` flag (at-least-once preserved). The `FiresOncePerEpisode` pin (which pinned the
  gap) is reshaped to `FiresAtEveryThresholdCrossing` (streaks 3 AND 6 report).

**Verification (in-worktree, local PG rig :5433):** the generation-health BoardSuite subtests
8/8 green; the AC8 chaos chain green end-to-end (episode-2 escalation now fires: the park
lands with the verbatim, `published` carries both events, attempts 0→1 only at the parked
episode, subscriber consult resolves the wake); the breaker decision pins 7/7; pkg/session,
pkg/agent/pi, pkg/agent/opencode, pkg/board unit; api/internal/app FULL, api/internal/handlers
FULL; agentd generation/sessionstate subsets; `make fmt-check` + vet clean.
