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

---

## Addendum (2026-12-14, the re-arm after the orchestrator salvage pointer) — merge verdict, the review-r3 finding fix, and the Phase-3 filings

### PR #2314's verdict

Merged (squash `91df76b34`, 2026-12-14T04:09Z) after three AI-review rounds. Rounds 1–3 carried ONE open correctness finding — `admitter-retry-wait-3min-truncation` — which the original pin set was structurally blind to: the admitter pins call `Admit` directly with a bare `context.Background()`, bypassing the delivery driver's real wrapper, so the production seam went unpinned.

### The finding, fixed in this fix-forward (branch `fix/provider-429-admission-budget`)

The production admission wraps `Admit` in the `#1313` 3-minute default ctx (`sessionstate/ledger.go` `attemptAdmission`; `AdmitterTimeout` unset on both legs in production — the only production caller of both admitters). Attempt 1's synchronous POST burns 30–120s of that window; the incident's flagship instructed wait ("Try again in 300 seconds") exceeds the remainder → `policy.Wait` died mid-wait ("admit: retry wait aborted: context deadline exceeded") and the ladder re-drove into the same truncation: the retry never landed on the board-worker surface the incident lived on.

Fix (the prior re-arm's uncommitted work, salvaged, independently verified, born-red-checked):

- `sessionstate.Admission429Budgeter` (NEW optional seam): an `Admitter` reports the worst-case wall clock its 429 retry WAITS can add to one admission — `agent.Provider429Policy.WorstCaseWaitBudget` ((MaxAttempts−1) × the single-wait ceiling).
- `attemptAdmission` widens the DEFAULT budget only (`3m + reserve`); an explicitly set `AdmitterTimeout` stays verbatim (the injectability discipline — the operator owns the whole window).
- `Provider429Policy.MaxWait` (default 600s — 2× the incident's flagship): a pathological instructed interval ("Try again in 3600 seconds") waits the cap, not the instruction; `BoundWait` is applied BEFORE the notice is built in BOTH retry loops (`SendWith429Retry` and the opencode admitter loop) — one honest wait, one honest notice ("retrying in 600s", the actual wait, never 3600s-then-600s).
- The reserve rides the seam on both legs: `opencodeAdmitter.Admission429Budget` (direct) and `piAdmitter.Admission429Budget` (via the pi authority seam's adapter — `pi.Adapter.Admission429Budget`); nil/degraded constructions report 0 (no retry loop reachable → plain default).
- `Effective429Policy`: ONE nil-policy resolution point — the loop, the adapters' budget queries, and the driver's widening can never disagree about the bound in force.

Pins (born-red, mutation-verified this session): `cmd/workspace-agentd/sessionstate/provider429_admission_budget_test.go` drives the REAL `attemptAdmission` wrapper through an admitter running the REAL `SendWith429Retry` with a deadline-observing fake clock — the instructed 300s lands INSIDE the default budget (3m + the 40m reserve), the identical request re-issued once, the notice rides, the row admits with the retry's id; the explicit-timeout pin proves no silent widening; the no-Budgeter pin proves no invented reserve. Admitter/cap twins on both loops (`TestOpencodeAdmit_InstructedWaitCappedAtMaxWait`, `TestAdapterSend_Provider429_InstructedWaitCappedAtMaxWait`, the policy unit table, `TestPiAdmitter_Admission429Budget`). Mutations: reverting the widening line → the driver pin RED with the exact truncation message; neutering `BoundWait` → both cap pins RED ("waits: [1h0m0s], want exactly [600s]"). Restored, all green: pkg/agent, pkg/agent/pi, pkg/agent/opencode, cmd/workspace-agentd/sessionstate, the agentd 429 pin set, `make fmt-check`, build+vet clean.

### Phase 3 — upstream filings (AC3)

- **pi (in-house harness): filed as board story `tsk-punctual-frontier-ambles`** (epic "Live-observed platform defects 2026-12-13", project prj-heavy-mint-pearls, 2026-12-14) — the charter-directed "own board" filing. It carries the Phase-1 repro (the `pkg/agent/pi/fixture_test.go` scripting hook + `pkg/agent/pi/provider429_pins_test.go` injection pins; the verbatim incident error), the full upstream contract (exact capped Retry-After wait, bounded backoff otherwise, default 5 configurable, one notice part per retry with the verbatim error, same-request re-issue, quota fail-fast, exhaustion to a structured failed turn), and the defense-in-depth posture (the PR #2314 bridge loop stays until the upstream loop ships; dial-down is a separate owner-gated decision).
- **opencode (external upstream `github.com/anomalyco/opencode`, pinned 2.4.5 per `runtimes/opencode/Dockerfile`): the filing is CREDENTIAL-BLOCKED** — the agentic-actor-coder App identity (README-LLM.md Rule 0b) holds an installation scoped to `lenaxia/llmsafespaces` only, and personal tokens are forbidden; filing on the external tracker is the owner's move. The exact repro and contract are carried HERE and in `pkg/agent/opencode/provider429_pins_test.go` (the v2WireFake injection rig) — hand the text verbatim to the upstream issue. Surfaced on the board row for the owner.
- **No fork-patching of pinned harness binaries**: nothing patched upstream-side; both legs' behavior lives in-repo as adapter-seam code + fixture pins (the level check's ruling holds).

### AC5 — the relay contingency stays a design note (owner-sign-off-gated, NOT implemented)

`design/0079_2026-12-14_provider-429-relay-contingency.md`: relay-side retry for PRE-STREAM 429s only (safe before any response bytes; a post-stream re-issue is a duplicate-user-message replay — forbidden), policy reuse, relay budget ≤ bridge budget, telemetry via the existing usagestream lane, env-gated default OFF. Explicitly NOT implemented in this story; requires owner sign-off (the charter's contingency clause).

### Provenance note

This fix-forward continues the salvage-pointer instruction ("if the PR diverges from the charter, fix forward"): PR #2314 merged before its review-r3 finding was fixed, so the fix-forward rides a fresh branch off main (`fix/provider-429-admission-budget`, off `78f9a8217` +1 docs commit) instead of the merged branch. The uncommitted in-flight work of the prior re-arm attempt (failed 2026-12-14T11:34Z mid-flight) was salvaged, re-verified line-by-line, born-red-checked by fresh mutation, and completed with the Phase-3/AC5 documentation — not restarted.

### The fix-forward PR

PR #2314's finding rides review as PR #2338 (`fix/provider-429-admission-budget`) — never self-merge; https://github.com/lenaxia/LLMSafeSpaces/pull/2338.

### 2026-12-14 re-arm wrap — charter verification + the in_review handoff

The re-armed claim (dual-elephant-waits, salvage pointer 2026-12-14) verified the merged work against the charter and handed off:

- **Charter verification verdict: the merge matches.** #2314 (squash `91df76b34`) carries Phases 1–2 (the injection fixtures on both legs, the bridge/admitter normalization, the class-level pins, no completed-empty 429 path); the fix-forward #2338 carries the r3 finding fix + Phase 3 (pi filing `tsk-punctual-frontier-ambles` exists on the board with the Phase-1 repro + contract; opencode credential-blocked, carried here) + AC5 (design note 0079, NOTE-ONLY). Locally green on the merge head `3c00beebc`: `make fmt-check`, `go build ./...`, and the full pin suites (pkg/agent, pkg/agent/pi, pkg/agent/opencode, cmd/workspace-agentd/sessionstate, the agentd 429 pin set incl. the two cap/notice twins).
- **Branch hygiene:** origin/main merged onto `fix/provider-429-admission-budget` (merge `3c00beebc`) — picks up the x/net v0.64.0 bump (the stale govulncheck GO-2026-7052 red predates this branch; owned by the x/net bump lane) and the #2337 mcp-tools scanner cap (the stale canary EOF red landed on main after this branch's 12:30Z CI run). No 429-seam files touched by the merge. Rationale rides the PR comment (2026-12-14 17:27Z).
- **Push credential note:** the `app-push` remote's embedded token 401'd (stale, not a rotation — the same mint procedure succeeded); a fresh Rule 0b JWT→installation-token mint pushed `9f9c28d07..3c00beebc` cleanly.
- **Stage:** `board_move_stage in_progress→in_review` with evidenceUrl=#2338 (2026-12-14T17:27Z). `board_wait ci_green(2338)` refused by design — event-waits arm from `in_progress` only; the row is `in_review`, so the CI rerun result reaches the wrap-up reviewer directly. Next moves: the wrap-up reviewer walks the criteria flags (ruling 2026-10-27, no worker self-certification), then the claim holder moves done. The 12:11Z `review / review` job failure on the pre-merge head was the AI review bot failing to POST its verdict ("agentic-actor-coder[bot] does not have write permissions" — infra, not a code finding; the verdict body never existed); the rerun on the merge head re-drives it.

### 2026-12-14 18:15Z verification leg (crimson-kitchen-kicks, the re-spawned live claim) — independent re-verify + the wait posture

A fresh claim leg (the 18:13Z prior leg died before its first write) re-walked the salvage-pointer checklist WITHOUT redoing work:

- **Independent re-verification at `ccf008249` (PR #2338 head): PASS.** The merged #2314 diff scope matches the charter file-for-file (the `pkg/agent` module + both adapter legs + the agentd wiring/authority + golden fixture + worklog/CHANGELOG/COORDINATE, squash `91df76b34` on main); every AC's evidence artifact re-checked in-tree (the pi `assistantReply` scripting hook, the class-level pins × both legs — 7 pi / 5 opencode pin funcs, the notice golden fixture, design note 0079 NOTE-ONLY, the Phase-3 filing references below); `make fmt-check` clean; the targeted 429 suites re-run green (`pkg/agent` incl. the 300s loop-contract suite, `pkg/agent/pi`, `pkg/agent/opencode`, `cmd/workspace-agentd/sessionstate`) — consistent with the re-arm's full-suite verdict and PR #2338's green CI at this exact head.
- **Wait posture confirmed:** `board_wait` event-waits arm from `in_progress` only (the re-arm's finding — refused from `in_review`); the claim holder parks on `subscribe_board(task)` + the orchestrator's wake instead. Next moves unchanged: PR #2338 merges (reviewer/owner — never self-merge), the wrap-up reviewer walks the criteria flags, the claim holder moves done.
- **New signal for the owner:** the Phase-3 pi upstream filing story `tsk-punctual-frontier-ambles` went **failed** at 2026-12-14T18:06Z (attempt 1, its own worker leg — separate lifecycle, not a defect in the filing). THIS story's AC3 is unaffected: the filing exists on the board with the Phase-1 repro + the upstream contract, and the worklog reference stands; the upstream implementation story needs its own re-arm.
- **PR #2338 check state re-confirmed at `ccf008249`:** all CI green; the red `review / review` is the known infra failure (the AI review bot cannot POST its verdict — "agentic-actor-coder[bot] does not have write permissions"; no verdict body exists to respond to; documented on the PR 17:34Z).

### 2026-12-14 19:02Z verification leg (live claim, salvage-pointer checklist re-walk) — nothing new to fix, the wait posture stands

The current claim leg (token live, stage `in_review` with evidenceUrl=#2338, lease 19:46Z) re-walked the salvage-pointer checklist without redoing work:

- **PR #2338 state at 19:02Z:** OPEN, MERGEABLE (`mergeStateStatus UNSTABLE` — solely the failing required `review / review` check), 0 reviews, no verdict bodies; the review-bot POST-permission infra red re-fired at 18:28Z (run 49359862039) after the 17:32Z one. No new review content → nothing to fix forward on this branch.
- **First-hand verification at HEAD `8e1e79fb7` (code-identical to `ccf008249`, docs-only delta):** `make fmt-check` clean; the four targeted 429 suites green with `-count=1` (`pkg/agent` incl. the 300s loop-contract run at 300s, `pkg/agent/pi`, `pkg/agent/opencode`, `cmd/workspace-agentd/sessionstate`) — consistent with both prior legs and with PR #2338's green CI at this head.
- **Board state:** stage `in_review` (entered 17:27Z), criteria flags unmet (the wrap-up reviewer's walk, ruling 2026-10-27 — no worker self-certification); `board_wait` from `in_review` remains refused by design (confirmed by both prior legs), so the claim parks on `subscribe_board` + the orchestrator wake.
- **Next moves unchanged:** PR #2338 merges (reviewer/owner — never self-merge; the UNSTABLE state is the infra check, documented on the PR) → the wrap-up reviewer walks the criteria flags → the claim holder moves done with evidenceUrl. The 18:59Z `last_attempt_failed` on the row is the failed review attempt lifecycle, not a code failure — no worker-side remediation exists.

### 2026-12-15 verification leg (vanilla-tuxedo-kicks, the re-armed live claim) — PR #2338 MERGED; the main-side re-verify; the in_review re-handoff

The event the 19:02Z leg parked on has fired; this leg re-walked the checklist against the merged tree without redoing work:

- **PR #2338 is MERGED** (2026-12-14T20:31:04Z, squash `ae2941d1e` — the r3 admission-budget fix + the Phase-3 filings, on top of #2314's squash `91df76b34`). Final rollup: Test (full suite + race), Board suite (PG), Frontend, Harness ABI schema, SDK contracts, all build matrices green. The two reds are the documented infra classes, neither touching the 429 seam: `review / review` (the review bot's POST-permission failure — no verdict body exists, same class as the 17:32Z/18:28Z reds) and `Lint` (`moveStageTx` gocyclo 69>65 — the slot-gate lane's justified suppression #2339/`90f99c2c6` already landed on main).
- **The re-claim:** the row re-claimed 2026-12-15T16:52Z (this leg; attempts 1, lease 17:37Z); the charter's claim token matches the live claim token — no mismatch, no re-claim needed. The stage reset to `in_progress` on the re-claim; the criteria flags remain unmet (the wrap-up reviewer's walk, ruling 2026-10-27, is still pending).
- **Main-side re-verification at `de1ad63be` (0.44.50) — the merged tree is the artifact of record now that both PRs are in:** `make fmt-check` clean; `go build ./...` and `go vet` over the four seam packages clean; the four 429 suites green with `-count=1` — `pkg/agent` (incl. the REAL-300s loop-contract run, 300.02s wall — the flagship instructed wait exercised end-to-end against the real clock), `pkg/agent/pi`, `pkg/agent/opencode`, `cmd/workspace-agentd/sessionstate` (fake-clock fast). The seam's last touch on main is the fix-forward itself (`ae2941d1e`; beneath it only the sibling story's owned #2335 delta) — the 0.44.45→0.44.50 release train never touched the 429 files.
- **AC evidence map re-confirmed in-tree on main:** AC1 the injection rigs (pi `fixture_test.go` scripting hook + the opencode `v2WireFake`) + the written per-leg finding (this worklog's Phases 1–2 sections); AC2 the classifier/loop/golden fixture + both legs' born-red pins + the no-completed-empty contract; AC3 the pi filing `tsk-punctual-frontier-ambles` (its own worker leg failed 18:06Z — separate lifecycle, the filing stands) + the opencode credential-blocked carry (the owner's move; the verbatim repro rides the pins + this worklog); AC4 the class table × both legs (`TestAdapterSend_Provider429ClassTable` on each suite); AC5 `design/0079_2026-12-14_provider-429-relay-contingency.md` — NOTE-ONLY, not implemented.
- **Next moves:** `board_move_stage in_progress→in_review` (evidenceUrl = this leg's docs-only PR, which links both merged PRs) → the wrap-up reviewer walks the criteria flags → the claim holder moves done.

### 2026-12-15 17:52Z re-spawn leg (the live claim, post-death re-walk) — no divergence, the in_review posture holds

A fresh leg of the same claim (the prior attempt died at 17:50:51Z pre-work — the row's reclaim and `last_attempt_failed` share that exact timestamp, the failed-attempt lifecycle class the 2026-12-14 legs documented; not a code failure, no remediation exists) re-walked the salvage-pointer checklist WITHOUT redoing work:

- **Charter-token/live-token match confirmed** via board_read with the charter claim token (read extended the lease to 18:37Z; cooldown passed; the stage machine holds `in_review`, entered 17:05:40Z). The criteria flags remain unmet — the wrap-up reviewer's walk (ruling 2026-10-27, no worker self-certification) is still the pending step.
- **Evidence chain re-confirmed:** PR #2314 MERGED (squash `91df76b34`) + fix-forward #2338 MERGED (squash `ae2941d1e`); the in_review evidence rides docs-only PR #2354 — **APPROVED** (reviewDecision APPROVED) and **CLEAN** at this leg's check (the docs-only Detect gate passes, so every heavyweight CI lane skips by design). Awaiting merge — never self-merge.
- **Freshness probe at HEAD `ea656bb6d` (code-identical to the 0.44.50-verified `de1ad63be`; the delta is this branch's own docs):** `make fmt-check` green. The heavy 429 suites NOT re-run — the 2026-12-15 leg ran them today at `de1ad63be` (incl. the real-300s loop contract, 300.02s wall) and nothing code-side changed since.
- **The 17:50:51Z row failure interpreted:** `board_health`'s recent_reclaims shows this row reclaimed at exactly `last_failure_at` (17:50:51.296012Z) — a reclaim-failure lifecycle event on the dead prior leg, NOT a review verdict or a seam regression. Same class as the 18:59Z (2026-12-14) `last_attempt_failed` the earlier legs ruled on.
- **Posture:** parks on `subscribe_board(task)` + the orchestrator wake (`board_wait` from `in_review` stays refused by design — confirmed by three prior legs). Next moves unchanged: PR #2354 merges (reviewer/owner) → the wrap-up reviewer walks the criteria flags → the claim holder moves done with evidenceUrl.

### 2026-12-15 18:40Z re-spawn leg (fabled-pillow-notices, the live claim, post-death re-walk) — the APPROVED+CLEAN evidence holds, the wait posture re-armed

A fresh leg of the same claim (the prior attempt died pre-work; `board_health`-class interpretation below; not a code failure, no remediation exists) re-walked the salvage-pointer checklist WITHOUT redoing work:

- **Charter-token/live-token match confirmed** via board_read with the charter claim token; the subscriber edge confirms this session IS the assignee (`fabled-pillow-notices`). The stage machine holds `in_review` (entered 17:05:40Z); lease to 19:24:36Z. The criteria flags remain unmet — the wrap-up reviewer's walk (ruling 2026-10-27, no worker self-certification) is still the pending step.
- **The 18:37:21Z row failure interpreted:** the 17:52Z leg's lease (extended by its board_read to exactly 18:37:21Z) expired → the reclaim lifecycle fired (`failure_count` 2, cooldown to 18:39:21Z, re-spawn holds the same charter token) — the same reclaim-failure lifecycle class the 17:50:51Z event was ruled under; NOT a review verdict or a seam regression.
- **PR #2354 re-verified first-hand at 18:40Z:** OPEN, reviewDecision **APPROVED**, **MERGEABLE/CLEAN** at head `5c5b09624` (== local HEAD; the branch is fully pushed). The 17:56Z CI rollup is all-green — the docs-only Detect gate passed (every heavyweight lane skips by design) and `review / review` ran **SUCCESS** this round (the POST-permission infra class did not re-fire). Awaiting merge — never self-merge.
- **Code-side drift since the 2026-12-15 main-side verification at `de1ad63be` (0.44.50): none** — the branch's delta is two docs-only commits (`ea656bb6d`, `5c5b09624`); the heavy 429 suites are deliberately not re-run (nothing code-side changed since today's green run incl. the real-300s loop contract).
- **`board_wait pr_merged(2354)` refused from `in_review`** (409 `stage_transition` — "board_wait enters a wait from in_progress only"), fourth first-hand confirmation across legs. The claim parks on `subscribe_board(task)` (edge armed this leg from `fabled-pillow-notices`) + the orchestrator wake.
- **Next moves unchanged:** PR #2354 merges (reviewer/owner — never self-merge) → the wrap-up reviewer walks the criteria flags → the claim holder moves done with evidenceUrl.

### 2026-12-15 20:39Z verification leg (thematic-echo-hauls, the re-armed live claim) — the row re-armed to in_progress; first-hand green re-verify; the in_review re-handoff

A fresh leg of the same claim (the prior leg's lease lapsed 19:24:36Z and the row was RE-ARMED) re-walked the checklist WITHOUT redoing work:

- **The re-arm, read from the row:** `board_read` at 20:39Z shows stage reset to `in_progress` (entered 20:30:27Z == `last_progress_at`), `attempts` back to 1, `failure_count` 0, `claim_incremented_attempts` true — the re-arm lifecycle (stage reset with the fresh claim, exactly the "the stage reset to in_progress on the re-claim" class the 16:52Z leg documented), NOT a review bounce and NOT a verdict. Charter token == live claim token (no mismatch, no re-claim needed). No wrap-up verdict recorded anywhere on the row — the criteria walk remains the pending step.
- **First-hand green re-verify at this head (merge-base `de1ad63be` = 0.44.50; the branch delta is docs-only):** `pkg/agent` FULL tree green `-count=1` (300.03s wall — the REAL-300s instructed-wait loop contract included), `pkg/agent/pi` + `pkg/agent/opencode` green, the six agentd pins green (`OpencodeAdmit_Provider429{RetryLands,QuotaFailFast,Exhaustion}`, `AuthorityPublishNotice_FansOutPartEndFrame`, both `Admission429Budget` twins), `make fmt-check` exit 0.
- **Main moved two commits above 0.44.50** (`cc9403689` board test scoping; `a5395f6a8` worklog-number rename) — computed file overlap with the branch's two files (COORDINATE.md + worklogs/1394): ZERO; PR #2354 stays conflict-free; all seven seam files re-confirmed present on `origin/main` at `a5395f6a8`.
- **PR #2354 re-verified first-hand at 20:39Z:** OPEN, reviewDecision **APPROVED**, every required check **SUCCESS** (the docs-only Detect gate passed, heavy lanes skipped by design), head `143d72625` == local HEAD (fully pushed); this leg's addendum rides the same PR branch. Awaiting merge — never self-merge.
- **Next moves unchanged:** `board_move_stage in_progress→in_review` (evidenceUrl=#2354) → the wrap-up reviewer walks the criteria flags → the claim holder moves done.

### 2026-12-15 20:45Z verification leg (elder-woodland-sweeps, the live claim, spawned at the in_review transition) — PR #2354 APPROVED+CLEAN at the settled head; the wait posture holds

A fresh leg of the same claim (session spawned 20:42:43.811Z, the exact `stage_entered_at` of the in_review move) re-walked the checklist WITHOUT redoing work:

- **Board read at 20:44Z:** stage `in_review` (entered 20:42:43Z), charter token == live claim token (no mismatch), criteria flags unmet — the wrap-up reviewer's walk (ruling 2026-10-27, no worker self-certification) remains the pending step. No wrap-up verdict anywhere on the row.
- **First-hand green re-verify at HEAD `685e7797a` (branch delta vs the 0.44.50-verified `de1ad63be` is docs-only — COORDINATE.md + this worklog, nothing code-side):** `make fmt-check` exit 0; the fast seam suites green with `-count=1` — `pkg/agent/pi` (1.5s), `pkg/agent/opencode` + filediff + wire, `cmd/workspace-agentd/sessionstate` (34s), and the six agentd pins (`OpencodeAdmit_Provider429{RetryLands,QuotaFailFast,Exhaustion}`, `AuthorityPublishNotice_FansOutPartEndFrame`, both `Admission429Budget` twins) all PASS. The real-300s `pkg/agent` loop contract deliberately NOT re-run: the immediately-prior (20:39Z) leg ran the FULL tree green at 20:39–20:44Z at this code-identical state (300.03s wall) and nothing code-side changed since.
- **Main drift check:** origin/main unchanged at `a5395f6a8` since the prior leg's check; all nine seam artifacts re-confirmed present on main (the two provider429 modules + golden fixture + both legs' pin files + the admitter/budget pin files + design note 0079).
- **PR #2354 re-verified first-hand at the settled head:** OPEN, reviewDecision **APPROVED**, MERGEABLE, head `685e7797a` == local HEAD; the 20:40Z check rollup **all-SUCCESS** — Lint (6m30s), `review / review` (SUCCESS — the POST-permission infra class did not re-fire this round), the docs-only Detect gate + Gitleaks/Trivy/govulncheck green, heavy lanes skipped by design; the pending checks were bounded-watched (~12 min) to settlement. Awaiting merge — never self-merge.
- **Posture:** parks on `subscribe_board(task)` + the orchestrator wake (`board_wait` from `in_review` stays refused by design — four first-hand confirmations across the 17:27Z/18:15Z/19:02Z/18:40Z legs; not re-attempted).
- **Next moves unchanged:** PR #2354 merges (reviewer/owner — never self-merge) → the wrap-up reviewer walks the criteria flags → the claim holder moves done with evidenceUrl.

### 2026-12-15 21:35Z verification leg (daring-bindery-refrains, the live claim re-armed in place at in_review) — the 21:27:51Z reclaim interpreted; the APPROVED+CLEAN evidence holds

A fresh leg of the same claim re-walked the salvage-pointer checklist WITHOUT redoing work:

- **The 21:27:51Z row failure interpreted:** `board_health`'s `recent_reclaims` shows task `2be43c6d` (this row) reclaimed at exactly `last_failure_at` (2026-12-15T21:27:51.292148Z) — the dead 20:45Z leg's lease-expiry reclaim lifecycle (`failure_count` 1, cooldown to 21:28:51Z); the re-arm held the same charter token and kept the stage machine at `in_review`. The same reclaim-failure lifecycle class the 17:50:51Z/18:37:21Z events were ruled under — NOT a review verdict, NOT a seam regression, no remediation exists.
- **Charter-token/live-token match confirmed** via board_read with the charter claim token (read re-armed the lease to 22:14:06Z). The criteria flags remain unmet — the wrap-up reviewer's walk (ruling 2026-10-27, no worker self-certification) is still the pending step. No wrap-up verdict anywhere on the row.
- **First-hand green re-verify at HEAD `82d8e89be` (branch delta vs the 0.44.50-verified `de1ad63be` is docs-only — COORDINATE.md + this worklog, nothing code-side):** `make fmt-check` exit 0; `pkg/agent/pi` ok (1.2s); `pkg/agent/opencode` + filediff + wire ok; `cmd/workspace-agentd/sessionstate` ok; all six agentd pins PASS (`OpencodeAdmit_Provider429{RetryLands,QuotaFailFast,Exhaustion}`, `AuthorityPublishNotice_FansOutPartEndFrame`, `OpencodeAdmitter_Admission429Budget`, `PiAdmitter_Admission429Budget`). The real-300s `pkg/agent` loop contract deliberately NOT re-run: the 20:39Z leg ran the FULL tree green at this code-identical state (300.03s wall) and nothing code-side changed since.
- **Main drift check:** origin/main moved `a5395f6a8` → `8b7e5bcf3` (+2: the #2355 readme front-door `7c07f13f6`, the mustJSON worklog closure `8b7e5bcf3`) — COORDINATE.md gained 2 rows on main, but the PR's mergeable stays **MERGEABLE** (GitHub's merge machinery resolves the two-row append); `pkg/agent/provider429.go`'s last main-side touch remains the #2338 merge `ae2941d1e` (seam untouched).
- **PR #2354 re-verified first-hand:** OPEN, reviewDecision **APPROVED**, **MERGEABLE**, every required check **SUCCESS** (the docs-only Detect gate + Lint + review/review + Gitleaks/Trivy/govulncheck green, heavy lanes skipped by design) at head `82d8e89be` == local HEAD (fully pushed). Awaiting merge — never self-merge.
- **Posture:** parks on `subscribe_board(task)` + the orchestrator wake (`board_wait` from `in_review` stays refused by design — five first-hand confirmations across legs; not re-attempted).
- **Next moves unchanged:** PR #2354 merges (reviewer/owner — never self-merge) → the wrap-up reviewer walks the criteria flags → the claim holder moves done with evidenceUrl.

### 2026-12-15 22:16Z verification leg (visioned-jockey-triumphs, the live claim re-armed in place at in_review) — the 22:14:21Z reclaim interpreted; the APPROVED+CLEAN evidence holds

A fresh leg of the same claim re-walked the salvage-pointer checklist WITHOUT redoing work:

- **The 22:14:21Z row failure interpreted:** the dead 21:35Z leg's lease (extended by its board_read to exactly 22:14:06Z) expired → the reclaim lifecycle fired (`last_failure_at` 2026-12-15T22:14:21.574903Z, `failure_count` 2, cooldown to 22:16:21Z, re-spawn holds the same charter token) — the same reclaim-failure lifecycle class the 17:50:51Z/18:37:21Z/21:27:51Z events were ruled under; NOT a review verdict, NOT a seam regression, no remediation exists.
- **Charter-token/live-token match confirmed** via board_read with the charter claim token (read re-armed the lease to 23:01:36Z). Stage machine holds `in_review` (entered 20:42:43Z, undisturbed by the re-arms). The criteria flags remain unmet — the wrap-up reviewer's walk (ruling 2026-10-27, no worker self-certification) is still the pending step. No wrap-up verdict anywhere on the row.
- **First-hand green re-verify at HEAD `ae221b4a1` (branch delta vs the 0.44.50-verified `de1ad63be` is docs-only — COORDINATE.md + this worklog, nothing code-side):** `make fmt-check` exit 0; `pkg/agent/pi` ok (1.1s); `pkg/agent/opencode` + filediff + wire ok; `cmd/workspace-agentd/sessionstate` ok (34s); all six agentd pins PASS (`OpencodeAdmit_Provider429{RetryLands,QuotaFailFast,Exhaustion}`, `AuthorityPublishNotice_FansOutPartEndFrame`, `OpencodeAdmitter_Admission429Budget`, `PiAdmitter_Admission429Budget`). The real-300s `pkg/agent` loop contract deliberately NOT re-run: the 20:39Z leg ran the FULL tree green at this code-identical state (300.03s wall) and nothing code-side changed since.
- **Main drift check:** origin/main moved `8b7e5bcf3` → `f9f83fd92` (+2: the #2360 canary post-merge verification worklog `0ac953ea4`, the repolint renumber `f9f83fd92`) — the 14 seam artifacts (two provider429 modules + golden fixture + both legs' pin files + the admitter/budget pin files + design note 0079) diff EMPTY against main since the fix-forward merge `ae2941d1e` (seam untouched); the branch's docs-only delta keeps PR #2354 **MERGEABLE/CLEAN** (`mergeStateStatus` CLEAN) against the drifted main.
- **PR #2354 re-verified first-hand:** OPEN, reviewDecision **APPROVED**, head `ae221b4a1` == local HEAD (fully pushed); the check rollup all-green — the docs-only Detect gate + Lint + `review / review` (the POST-permission infra class did not re-fire) + Gitleaks/Trivy/govulncheck SUCCESS, heavy lanes skipped by design. Awaiting merge — never self-merge.
- **Posture:** parks on `subscribe_board(task)` + the orchestrator wake (`board_wait` from `in_review` stays refused by design — six first-hand confirmations across legs; not re-attempted).
- **Next moves unchanged:** PR #2354 merges (reviewer/owner — never self-merge) → the wrap-up reviewer walks the criteria flags → the claim holder moves done with evidenceUrl.
