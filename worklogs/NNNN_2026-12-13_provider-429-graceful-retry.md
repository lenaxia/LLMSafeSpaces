# Worklog: The provider-429 first line of defense — the harness bridges wait out retryable 429s, surface every wait, and never render a 429 turn completed-empty

**Date:** 2026-12-13
**Session:** tsk-regal-rodeo-pricks (branch `fix/provider-429-graceful-retry`, off origin/main @ 0d575da0d)
**Status:** Complete — PR #2314 in review (https://github.com/lenaxia/LLMSafeSpaces/pull/2314) — never self-merge

---

## Objective

The 2026-12-13 provider-exhaustion incident, bridge half: a gateway 429 ("No deployments available for selected model, Try again in 300 seconds" / the relay FreeUsageLimitError) surfaced as a completed-EMPTY turn — no retry, no notice, no trace. The sibling story (tsk-warped-nectar-rushes, branch `fix/provider-error-turn-surfacing`) owns the platform side (failed-turn surfacing, cause-class policy, breaker, probe); THIS story owns the first line of defense INSIDE the harness bridges: retryable 429s are waited out (exactly Retry-After when the verbatim text instructs one; bounded exponential backoff otherwise) with the SAME request re-issued, bounded (default 5, configurable); each retry emits a NOTICE PART so the pause is visible and intentional; quota 429s (no retry semantics — waiting cannot help) fail fast; retry exhaustion lands the structured failed turn with the last verbatim error + attempts-made. In-flight turn context is preserved across retries (same request, no charter re-entry, no duplicate user-message replay).

---

## Work Completed

### The shape decision — where the 429 is observable, and what "same request" means here

The provider call happens INSIDE the harness process (pi's RPC child; opencode serve) — no HTTP response header ever reaches platform code. The retry semantics ride the gateway's own words: the verbatim error text IS the wire ("Try again in 300 seconds", "Retry-After: 0", the quota family's FreeUsageLimitError). The bridge's only honest retry of a harness-driven provider call is the same prompt again:

- **pi:** `Adapter.Send` = deliver(prompt) → settle wait → authoritative page read; the re-prompt re-runs the identical command (same text/opts/dedupeKey). Harness-side cost: pi persists a second user entry for the re-issued prompt (no keyed upsert on pi's RPC surface — #2273's recorded finding). The PLATFORM-level delivery is unchanged: one message, one dedupe key, no charter re-entry, no ledger row — the transcript's two same-text user entries are the harness store's honest record of one request re-issued. Pinned as such.
- **opencode V1 (both drivers):** the POST returns the assistant message synchronously; the re-POST re-sends the IDENTICAL body. On the BOARD path (`opencodeAdmitter.Admit`) the body carries the same `messageID` — the pinned harness's keyed upsert makes the re-POST IDEMPOTENT (G1-verified same-ID semantics already in the file's history): no second user message even harness-side.
- **opencode V2:** the store wire models no verbatim provider error (`translateV2Message` has none to attach) — an unclassifiable V2 turn-end stays single-attempt (pinned honestly; the sibling story's surfacing is that shape's net).

### The harness-agnostic contract — `pkg/agent/provider429.go` (NEW)

- `ClassifyProvider429(errText)`: 429-signature detection (standalone `429` token / "too many requests" / "rate limit") + interval parsing in precedence order (header-style `Retry-After: N`, the gateway's "try again in N seconds/minutes", retry-language-without-a-number → backoff class) + the quota family (FreeUsageLimitError / usage-limit / quota / free-tier / billing — matched ONLY when no interval parsed; a quota text that echoes an interval is believed). Bare 429s fall to the bounded backoff (transient-capacity assumption; the bound caps the damage, the sibling's breaker is the safety net).
- `Provider429Policy` + `Default429Policy()`: MaxAttempts total attempts (env `LLMSAFESPACES_PROVIDER429MAXATTEMPTS`, default 5; < 1 disables retries — the test lever), backoff base/cap (2s/60s), injectable ctx-aware `Sleep`.
- `SendWith429Retry(ctx, policy, sessionID, sink, send)`: the attempt closure re-issues the identical request; per retry it emits `NoticePart` (the normalized text part: `provider rate-limited — retrying in 300s (attempt 2/5): <verbatim>`) through the sink; a zero interval retries immediately; exhaustion annotates the failed turn's error (LAST verbatim first + "retries exhausted after N attempts"); a cancelled send aborts its wait and still surfaces the failed attempt; non-429 and quota classes return untouched (fail fast).

### The two adapter legs

- **pi (`pkg/agent/pi/adapter.go`):** `Send` restructured into the attempt closure (deliver → settle → page read), `SendWith429Retry` for default admissions; steer/queue single-attempt byte-identical. Additive options `With429Policy` / `With429NoticeSink` (NewAdapter went variadic-options — the positional form compiles unchanged). The sidecar's authority seam (`sessionstate_pi_wiring.go`) wires the notice sink late-bound through `Authority.PublishNotice`.
- **opencode (`pkg/agent/opencode/adapter.go` + `adapter_v2.go`):** V1 `Send` and the `sendV2` dispatch arm wrap their POST/await in the same loop (model-set stays session state outside the attempt); the same options. The BOARD path's `opencodeAdmitter.Admit` (`cmd/workspace-agentd/sessionstate_wiring.go`) decodes the FULL V1 response (`ocAdmitMessage` — Info.ID + the message-level provider error) and runs the classifier-driven loop inline (`ClassifyProvider429` / `BackoffStep` / `Wait` / `NoticePartABI` — the ONE classifier source); exhaustion fails the admission loudly (`admit: <verbatim> (provider rate-limited — retries exhausted after N attempts)`) so the ladder's attempt recording carries the cause; quota fail-fast resolves the admission with the failed message's id (delivered — the failed turn rides the store for the sibling's surfacing; no burn).

### The notice's session-surface leg — `sessionstate.Authority.PublishNotice` (NEW method)

The notice part must be VISIBLE during the wait. The one live surface both harness legs' drivers share is the in-pod authority's projection + fanout. `PublishNotice(sessionID, part)` applies ONE platform-authored `EVENT_TYPE_PART_END` event carrying the complete text part via `applyLocked` — the one fold that upserts a part WITHOUT fabricating harness state: PART_START marks busy (synthetic busy is forbidden), `applyHarnessEventLocked` never applies for platform-authored events (the anti-#2040 emission-site rule — no synthetic turn-end), and no presence ordinals feed from it (the reaction fold counts TOOL parts only). Dropped during the boot buffering window. The usagestream lane (#2118) and the chat SSE fold the frame — the wait is visible and intentional, not a hang. Deliberately NOT persisted to the harness store (the notice is a live-episode signal; the failed attempt's durable record is the translation surfaces' failed turn).

### Golden fixture (AC4)

`pkg/agent/testdata/provider429_notice_golden.json` + `TestProvider429_NoticeGoldenFixture`: the normalized notice shape in BOTH wire forms (session-contract Part + ABI Part) plus the exhaustion reason — the cross-leg regeneration gate. Both legs' pins assert their emissions byte-identically against `agent.NoticePart`/`NoticePartABI`; no pre-existing golden changed (the retry re-issues the already-pinned shapes — pi's `commands_golden.jsonl` prompt line, the opencode SSE goldens).

### Pins (all born-red, mutation-verified)

- `pkg/agent/provider429_test.go`: the class table (capacity+interval, quota, Retry-After: 0, malformed, bare 429, non-429s), the loop contract (retry-lands, quota fail-fast, exhaustion, zero-delay, backoff steps + cap, disabled lever, ctx-cancel, send-error passthrough, env lever), the notice/exhaustion text shapes.
- `pkg/agent/pi/provider429_pins_test.go` + `pkg/agent/opencode/provider429_pins_test.go`: the SAME class table × both harness rigs (fixture-transport / V1 wire fake), retry-lands born-red (identical re-issued prompts/bodies, exact 300s wait, notice text, normal completion), exhaustion, steer-single-attempt, the failed attempt stays failed in the transcript, the V2 no-verbatim single-attempt limit, the notice's cross-leg identicalness.
- `cmd/workspace-agentd/provider429_admitter_test.go`: the board-path table (retry-lands with byte-identical bodies, quota fail-fast, exhaustion), `PublishNotice`'s fold (one `PART_END` frame, no busy fabrication).
- **Born-red verified by mutation:** the retry loops neutered on both legs (`return attempt()`) → every retry-lands/class/exhaustion pin goes RED (single attempt, no waits, no notices — the incident's shape); restored, all green.

---

## Verification

- `go build ./...` clean; `go vet` on the touched trees clean; `make fmt-check` green.
- Suites: `pkg/agent`, `pkg/agent/pi`, `pkg/agent/opencode` (+filediff/wire/systemnotices), `cmd/workspace-agentd/sessionstate` all green; the full `cmd/workspace-agentd` suite fails ONLY on the pre-existing environmental set — verified identical on a pristine base-commit worktree (0d575da0d): the six `TestPiRefreshEnv*`/`TestPiSupervisor_SetSpawnEnvStores`/`TestPiChildCmd_*` /exchange-permission failures and the two documented `TestSupervisePiSubprocess` 60s timeouts (the same note the #2165/#2174 lanes recorded).
- Coordination with the sibling lane: my branch is off the SAME base (0d575da0d); the only shared file is `cmd/workspace-agentd/sessionstate/authority.go` — my addition is a NEW method (`PublishNotice` after `IngestForTest`), their changes are the `Config.GenerationBreaker` field + the breaker observation inside `applyHarnessEventLocked` — disjoint hunks, both landing orders compose. My retry consumes the failed-turn ERROR shape their translation attaches; on pi/V1 the verbatim error already rides main's translation (stopReason=error / message.error), so this branch is self-sufficient for the retryable classes while the silent-empty repair composes on merge.

---

## Files

`pkg/agent/{provider429.go (NEW), provider429_test.go (NEW), provider429_golden_test.go (NEW), testdata/provider429_notice_golden.json (NEW)}`, `pkg/agent/pi/{adapter.go, fixture_test.go (assistantReply scripting hook), provider429_pins_test.go (NEW)}`, `pkg/agent/opencode/{adapter.go, adapter_v2.go, provider429_pins_test.go (NEW)}`, `cmd/workspace-agentd/{sessionstate/authority.go (PublishNotice), sessionstate_wiring.go (admitter retry + notice wiring), sessionstate_pi_wiring.go (seam notice sink), provider429_admitter_test.go (NEW)}`, `CHANGELOG.md`, this worklog, `COORDINATE.md`.
