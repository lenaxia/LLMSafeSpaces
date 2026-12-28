# Worklog: provider deadline for a hung provider (#2585)

**Date:** 2026-12-28
**Session:** tsk-zesty-glacier-paints: bounded first-token + total deadline, typed timeout outcome, J4 asserts the timeout path
**Status:** In review

---

## Objective

S4's journey J4 showed that a provider which accepts the connection and
never responds has no deadline at any layer (#2585). The only way out was
the user's Stop. Goal: a hung provider ends the turn within a
configurable deadline, the user sees a typed timeout outcome, and J4
asserts that path.

---

## The layers a turn passes through (first-hand)

| Layer | Deadline before this change |
|---|---|
| API `POST /message` → agentd act | none on purpose (`sessionActHTTPClient` has no timeout; the request context bounds only the caller) |
| API async outbox → agentd ledger | 3m30s, but it bounds ADMISSION, not the turn |
| API `session_hung` alert | alert only, after 15m busy + 30m without a message; aborts nothing |
| agentd admitter / presence / busy lease / promotion stall | none ends a busy harness turn; forced settle needs the harness to say idle |
| agentd generation breaker | counts zero-part turns AFTER they end; a hung turn never ends |
| relay-proxy / relay-router | `ResponseHeaderTimeout` 5m, only on the relayed path; a body stall is never cut |
| opencode 2.5.1 provider block | the writer rendered no `timeout`/`headerTimeout`/`chunkTimeout`; 2.5.1 sets none of its own for a custom provider (9+ minutes observed) |
| pi 1.10.0 | already bounded: `httpIdleTimeoutMs` default 300000 drives undici `headersTimeout` + `bodyTimeout` |

## Decision: the deadline lives in the harness's provider request

opencode 2.5.1 supports three provider settings (read from the binary's
schema): `headerTimeout`, `chunkTimeout`, `timeout`. Probed live against a
mock upstream with 6s/6s/10s bounds:

| Mock shape | Recorded failure (`error.type` = `provider.transport`) | Attempts |
|---|---|---|
| accepts, never answers | "Timed out waiting for response headers" | 4, then terminal (~38s) |
| one chunk, then silence | "Timed out waiting for response data" (partial content kept) | 4 |
| a chunk every 2s forever | "Timed out waiting for the response to complete" | 4 |

Because the harness records the failure on the message and the idle
item, every reader (history, SSE, the board breaker) sees the same typed
outcome. An agentd-side interrupt was rejected: it would show `aborted`
in the harness-owned history, add a check/act window, and need the turn
identity machinery. The bounds are per provider REQUEST, not per agentic
turn: long tool work between healthy requests is not a hang.

Defaults 300s / 300s / 3600s. 300s matches pi's own default, leaves room
for gateways that hold headers until the first token and for reasoning
models that stream nothing while thinking. A hung provider ends a turn
after about 4 × firstToken.

## Work completed

- `pkg/agent/opencode/providerdeadlines.go`: `ProviderDeadlines`,
  `WithProviderDeadlines`; `rebuildLocked` renders the bounds into every
  provider block (credential, relay, blocks carried over from the boot
  materialize), overwriting a prior render, plus a deadline-only
  `opencode` block for the auth-store (zen) class (review r1, below).
  0 renders the disabled form.
- `translate.go`: `provider.transport` + "Timed out waiting for …" →
  `provider_timeout`, on the message and on the idle record.
- `pkg/session`: `ErrCodeProviderTimeout` in the closed vocabulary;
  fixture + frontend table row ("The model provider did not respond in
  time").
- agentd: `LLMSAFESPACES_PROVIDER_{FIRST_TOKEN,STALL,REQUEST}_TIMEOUT_SECONDS`
  at the one opencode writer construction site.
- controller `--provider-*-timeout-seconds` → both agentd containers;
  Helm `controller.providerDeadlines`.
- `spec/tla/TurnLifecycle.tla`: `Finish` lost its weak fairness (every
  liveness property had silently assumed the provider always answers);
  `ProviderTimeout` added; `GenerationBounded` + `TimeoutOnlyWhileGenerating`.
  `NEG_NoTurnDeadline` (Deadline = FALSE) must fail `GenerationBounded`.
  Lane config: 190,507 distinct (was 141,689). D1 (deadline also in
  `ask`) verified RED on `TimeoutOnlyWhileGenerating`. Design/PR3 configs
  still fail on their documented first properties.
- `spec/tla/GenerationBreaker.tla`: the `timeout` verbatim joins the
  unknown class (8,244 distinct, unchanged); `ClassifyGenerationCause`
  pins the two verbatims.
- J4 (`local/s4-failure-journeys-e2e.sh`): J4b now asserts the deadline
  path with no user action (`provider_timeout` + "Timed out waiting for
  response headers" within 6 × firstToken + 60s); J4c keeps the abort
  path. The nightly install sets firstToken 30s / stall 120s; `s4-slow`
  now streams headers first so J3's 90s window stays under both bounds.
- Real-binary pin `TestV2ProviderDeadline_HungProviderEndsAsProviderTimeout`
  in ci.yml's 2.x lane.

## Review r1 (CHANGES_REQUESTED on 2b18bdaab)

- **Overflow.** A seconds value ≥ 9,223,372,037 wrapped
  `time.Duration(secs)*time.Second` negative, and `setBound` rendered the
  disabled form with no warning. `opencode.MaxProviderDeadlineSeconds` =
  2,147,483 s (about 24.8 days, the largest whole-second millisecond value
  in a signed 32-bit int; Node clamps a larger timer delay to 1 ms, checked
  locally with `setTimeout(…, 2**31)` → TimeoutOverflowWarning "set to 1").
  agentd treats a larger value as malformed (warn, default):
  `TestProviderDeadlinesFromEnv_OverflowDefaults` ("9999999999" → shipped
  defaults; RED with the clamp removed: −2346317h…). The controller
  refuses startup for a larger flag value
  (`TestProviderDeadlineFlags_ValidateRefusesOverflow`), so the operator
  sees the typo instead of a silently ignored knob.
- **The auth-store class (orchestrator decision: fix, not document).**
  The zen credential (`AuthStoreDelivered`) reaches opencode through
  auth.json and renders no provider block, so the writer had nothing to
  stamp. The armed writer now adds a deadline-only block,
  `provider.opencode = {"options":{headerTimeout,chunkTimeout,timeout}}`,
  unless a relay is set (it disables the built-in provider) or a real
  `opencode` block exists (stamped as before). The block is re-decided on
  every render (a carried-over one is dropped first) and never counts
  toward model resolution. Proven on the pinned 2.5.1
  (`provider_deadline_authstore_integration_test.go`, in the ci.yml 2.x
  lane): with the zen key in the pre-boot auth.json and every outbound
  HTTPS request into a CONNECT black hole, the zen turn ends as
  `provider_timeout` "Timed out waiting for response headers" (~54 s at a
  3 s bound); the unarmed twin is still open after 45 s; the armed and
  unarmed boots serve the same key-gated zen catalog, which is larger than
  the keyless one (87 vs 9 models measured), so the block keeps what the
  credential unlocks. Before the writer change the armed pin failed at
  its render assertion. Also checked live once against opencode.ai with a
  synthetic key: armed and unarmed fail identically ("Reconnect OpenCode
  Console to continue."), so the block does not change the auth path.

## Follow-ups

- pi: already bounded by its 300s idle default, but the platform does not
  render the knob into pi's settings.json and pi's undici timeout error is
  not yet mapped to `provider_timeout` (unverified wire text): #2630.
