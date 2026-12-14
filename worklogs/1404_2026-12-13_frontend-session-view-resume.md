# Worklog: The session-view death on mid-turn click-away/click-back — the busy lease's single-legged truth and the fold's live evidence

**Date:** 2026-12-13
**Session:** Fix the session-view resume (tsk-fabled-larkspur-drills; owner evidence 2026-12-13, pi AND opencode 2.4.5 sessions)
**Status:** Complete (PR iterating with the AI reviewer)

---

## Objective

Mid-turn, clicking away from a session and then back leaves the view dead: (1) the session no longer shows as busy, and (2) no new messages stream in — the view stays dead until the turn ENDS (the end-of-turn reconcile revives it with the full history). The owner observes the no-new-messages symptom on BOTH harnesses (pi phrase-keyed and opencode 2.4.5 additive-pair sessions) — the fix must hold on the harness-agnostic SSE path, not a pi-specific leg. Deliverable: root cause + fix + a born-red Playwright instance pin + a CLASS-level regression matrix parametrized over the return paths (route change, tab switch, full reconnect) × both harnesses, so "a returning viewer sees a dead view" is a failing test for any future change.

This is the second worker on the story: the prior attempt (lunar-echo-wounds, 07:43 stream-break casualty) and its successor (died 17:15 mid-suite) left the worktree with the fix, the specs, and 540 passing ChatPage unit tests. This session salvaged that state, re-derived the root cause against the code (every claim below re-verified on the rebased head), de-flaked the e2e mock, re-proved born-red, ran the full gates, and carries the PR.

---

## Root cause (re-verified against the code on the rebased head)

Two legs, one contract breach — the session view's busy/streaming display truth is a SINGLE-LEGGED leased cache that ignores the live evidence riding the very stream that delivers the messages:

**Leg 1 — the provider's busy entry can be removed mid-turn, and nothing re-latches it.** `SessionActivityProvider.busySessions` is a 30s lease (`BUSY_LEASE_MS = 30_000`) whose refresh sources are exclusively user-stream evidence: transition deltas (the presence watcher emits on transitions only) and presence-flight commits. Since #2151 lane 4b (222c2d820, 2026-12-08 — the frontend truth re-sourcing: presence-backed busy flight, lease 30s), the flight's authority is the `session_presence` read. The flight commit's removal path (`SessionActivityProvider.tsx:1332`) governs every entry whose confirming evidence the cursor supersedes: `if (entry.confirmEventId === undefined || entry.confirmEventId > cursor) continue;` — a delta-latched entry (confirmEventId ≤ the flight's cursor) with the flight's row answering `derived_busy:false` (the stale/degraded presence read — the honest-unknown shape the lane-4b design itself names) is **removed**. Mid-turn there is no busy→idle transition for the watcher to re-emit, so no delta ever re-latches; the entry is gone for the rest of the turn. The commit's idle mirror also flips the sessions-cache row to idle (the sidebar badge dies with the provider entry).

**Leg 2 — ChatView's render gate is keyed to that map.** `streaming = localStreaming || isSessionBusy(provider)`. With the entry gone: the StreamingIndicator disappears AND every streamed part is hidden (`streaming && hasStreamedContent`) — even though the contract stream (re-armed snapshot-first on the return, the fold saying BUSY) keeps delivering PART_DELTAs into `sseStreamParts`. The view is dead until turn end, when contract SESSION_STATUS idle → `reconcileOnIdle` → history refetch → the full messages appear. That is the owner's symptom verbatim, on both harnesses — the busy latch and the fold are harness-agnostic (the fold's session rows carry phrase keys; the alias seam resolves the opencode additive pair).

The navigation in the owner's report is when they LOOKED, not necessarily when it died: the lease recheck fires ~30s into a turn regardless, and the away window is exactly when nobody is watching the badge. The click-away/click-back shape matters for a second reason — the returning viewer re-mounts the contract stream and re-seeds the fold (snapshot-first), which under the fix is precisely the live evidence that heals the view on arrival.

## The fix (harness-agnostic: the contract fold is the pod's projection for BOTH harness shapes)

1. **`confirmSessionBusy` (SessionActivityProvider):** the BUSY half of the contract-stream bridge (the idle half, `clearSessionBusy`, already existed — #1687's lane): live contract-stream evidence for the viewed session re-latches the busy entry. Half-lease throttled (once per 15s window per session, never per delta — the FC-6 audit's render-cost discipline); clears the wipe's memory and hands the recheck cadence back to the lease (same parity as the busy delta); un-aborts the #786 interrupted marker; mirrors the sessions-cache row back to active. The authority still governs between confirms: the confirm carries no user-stream ordering id, so the entry keeps its existing `confirmEventId` (a delta-confirmed entry stays fresher-than-cursor, a REST-seeded entry stays governed by the next snapshot) — the D10 discipline is untouched.
2. **ChatPage, fold-publish leg:** the fold-sync effect (`contractStream` identity change) that sees the viewed session BUSY in the fold calls `confirmSessionBusy`. This is the mount/return/reconnect leg: the snapshot-first reconnect re-delivers the fold to every returning viewer, so the badge heals on arrival even if it died while the viewer was away.
3. **ChatPage, delta leg:** `PART_START`/`PART_DELTA` for the viewed session re-confirm (throttled in the provider) — covers the pure-streaming stretches between fold publishes.
4. **ChatView gate:** `streaming={streaming || foldSaysViewedBusy}` where `foldSaysViewedBusy` is the viewed session's fold status — the pod's live authority rides the same connection as the deltas. With the provider entry dead but the fold BUSY, the indicator and the streamed parts render regardless.
5. **Queue gate unified with the pod's truth:** `isSessionBusy || streaming || foldSaysViewedBusy || queue...` — a send during a fold-BUSY dwell now enqueues (the healthy busy-session path) instead of racing direct through the dead-view state. To keep the stuck-session auto-abort's product rule (a user send during the dwell is active engagement — the anchor drops), the abort-anchor reset moved from `doSendNow` to `handleSend` so BOTH send paths (direct and enqueued) drop the anchor.

## The pins

**Instance pin (`frontend/tests/e2e/session-view-resume.spec.ts`):** a faithful live-stream mock (a real `node:http` server holding both browser streams open — the production shape; REST mocked at the Playwright-route level, host-agnostic so the `env.json` redirect at the in-test server keeps matching). The turn runs: contract stream delivers snapshot(BUSY) + continuous PART_DELTAs; the user stream carries the turn-start busy delta. Three tests: (a) the plain-navigation control — same-workspace away/back keeps busy + live deltas; (b) the instance pin — the degraded-authority kill (a busy-snapshot flight answering `derived_busy:false` for the live session, the exact mid-turn event the 30s lease recheck surfaces when the presence read is stale) lands while the viewer is away; on return the view must show busy AND stream new deltas before turn end (no idle is ever delivered); (c) the badge-heal leg in isolation — the kill lands while the viewer watches and the badge must return within a delta tick.

**Class-level matrix (`frontend/tests/e2e/session-view-resume-matrix.spec.ts`):** parametrized over return paths × harnesses — `session-switch` (tab switch: same-workspace sidebar navigation, ChatPage stays mounted, the render buffer resets), `route-change` (ChatPage unmounts; the contract stream tears down and re-arms snapshot-first on return), `full-reconnect` (a full client reboot mid-turn via `page.reload()`, then the return) × `phrase-only` (pi — the phrase is the wire id) and `additive-pair` (opencode — rows carry the harness internal id; the alias seam resolves them client-side). Every cell lands the degraded-authority kill while the viewer is away and asserts the session-view contract after the return: busy badge + streaming indicator + a delta emitted after the assertion began (the live counter plus headroom) visible in the DOM. Plus a false-green guard: the stale flight's removal is genuinely observable (the badge transit), so a future mock/app change cannot silently weaken the matrix.

**Born-red (verified this session, on the rebased head, with the final mock):** `git stash` the tracked fix (specs are untracked, so they ride) → **9 failed / 1 passed** (4.0m; every kill cell fails on the badge/indicator/delta assertions — the dead view; the one passing test is the plain-navigation control, which is correct: pre-fix, navigation alone did not kill the view — the kill mechanism is the stale flight, and the control pins that distinction). Restore → **10 passed**, then 9 further consecutive clean full-suite runs (90/90 executions) after the mock de-flake below.

**Unit tests:** 21 ChatPage spec families updated to the new contract (the provider mock gains `useConfirmSessionBusy`; `contractIdleBridge` baseline now latches at mount from the fold-BUSY seed — the fix's point — and its idle delivery flips the fold like the real `applySequenced` does; the stuck-session send test now asserts the enqueue path with the anchor still dropping; `hookcount` 83→84 for the new hook). Full frontend unit suite: **247 files / 2838 tests, all passing** (558s). The updated `contractIdleBridge`/`reconnect` assertions are red-first unit pins of the new contract (they fail on pre-fix code), matching the repo's red-first convention for contract changes; the born-red requirement itself is carried by the e2e pins.

## The e2e mock de-flake (this session's addition)

The prior worker's mock ran one delta interval PER connection. During reconnects/reloads the dying connection's timer kept advancing the shared server-side seq while writing to its dead socket — the live page never saw those seq numbers (DOM gaps: `d109 d111 d113…` missing d110/d112/d114 — captured in a failed run's error context) and the delta-arrival assertion timed out on a view that was actually alive. Replaced with a SINGLE-OWNER delta pump: exactly one interval writes the pod's live tail to the LATEST contract connection, and the sequence only advances while a live viewer is attached (a failed write parks the pump until the next connection re-arms it). The pod has one truth; the mock now models it. Also collapsed a double `setupRestMocks` registration left in both specs. Post-fix stability: 10/10 × 10 runs; the residual cold-vite first-boot contention class (two workers racing the module compile) is covered by the config's `retries: 1` and the wide webServer readiness window — the repo's stated flake discipline.

## Key decisions

- **The fold is the second truth leg, not a replacement.** The provider's leased busy map stays the queue-gate/recheck authority between confirms (D10 untouched); the fold — the pod's own projection, delivered on the same connection as the deltas — becomes display truth and a re-latch source. Harness-agnostic by construction: the fold's rows are the platform's session projection for phrase-keyed (pi) and additive-pair (opencode) sessions alike.
- **Half-lease throttle on the confirm** — the write happens at most once per 15s window per session: never per delta (the FC-6 audit's every-delta-re-render cost), yet always within one lease of any live evidence.
- **The kill is test-driven, not lease-driven, in the pins** — deterministic repro of the mechanism (the flight commit's removal) without 30s lease waits; the real system's timing differs but the mechanism is identical. The matrix's false-green guard keeps the removal observable.
- **The queue gate folds `foldSaysViewedBusy` in** so a send during a mid-turn dwell takes the healthy busy-session path (enqueue) instead of racing direct through the dead-view state — and the abort-anchor reset moved to `handleSend` so both paths preserve the "a user send during the dwell is active engagement" rule.

## Blockers

None. (App-identity auth for the push was re-verified working this session — installation token minted from `/home/sandbox/.secrets/agentic-actor-coder.2026-09-28.private-key.pem`; the ambient `GH_TOKEN` personal token was NOT used for any commit/push/PR, per README-LLM.md Rule 0b.)

---

## Gate evidence (rebased head, this session)

- `npx vitest run` — 247 files / 2838 tests passed (558s).
- `npx playwright test tests/e2e/session-view-resume.spec.ts tests/e2e/session-view-resume-matrix.spec.ts` — 10 passed, ×10 runs (90/90).
- Born-red: same command on the stashed fix — 9 failed / 1 passed (the control).
- `npm run typecheck` (tsc --noEmit, includes tests/e2e) — clean; `npm run lint` — 0 errors (7 warnings, all pre-existing in generated ABI files + BoardPage.tsx, untouched by this diff).
- `make fmt-check` — clean.

---

## Round-1 remediation (the follow-up PR, 2026-12-14)

PR #2326 was merged by the orchestrator at 2026-12-14T08:35:27Z (squash 0ce710c04) with the round-0 review still CHANGES_REQUESTED — the merge authority is the orchestrator's, and the four findings are live defects in main the moment the squash lands. This leg lands them as a follow-up PR (`fix/frontend-session-view-resume-round1` off origin/main @ 50ac2b90d):

- **Finding 1 (robustness — the per-delta hot path):** the throttle decision hoisted above every leg: `confirmSessionBusy` reads the render-committed map through `busySessionsRef` (a `useRef` mirror kept current by an effect) and early-returns inside the half-lease window BEFORE the wiped-memory clear, the #786 un-abort, and the sessions-cache mirror. A one-render-stale throttle read is acceptable for a 15s window gating a ≥700ms-cadence evidence source — a stale read only defers a confirm to the next delta, and the `setBusySessions` updater re-checks under the true `prev` as the write's own authority (no false-negative write: the inner guard is the write's gate).
- **Finding 2 (test-integrity — the confirm's own contract):** new `SessionActivityProvider.confirmBusy.test.tsx` — CB-1 (the throttle gates EVERY leg: `setQueryData` on the sessions cache asserted SILENT within the window and exactly once per eligible confirm — the reviewer's requested `TestConfirmBusy_NoCacheMirrorWithinWindow` shape), CB-2 (D10 behaviorally: a delta-confirmed entry keeps its broker `confirmEventId` across a confirm; a degraded flight with a superseding cursor still removes it), CB-3 (the REST-seeded 0-stamped entry stays governed after a confirm), CB-4 (the #786 un-abort), CB-5 (the post-kill heal re-latch). 4 tests in the provider's own home (the ten adjacent `SessionActivityProvider.*.test.tsx` families' pattern: fake-timer lease sweeps, a pushed-reader SSE stream, a QueryClient probe).
- **Finding 3 (test-integrity — the swallowed guard assertion):** the matrix's false-green guard no longer swallows: the helper gained `pauseDeltas()`/`resumeDeltas()` (the pump parks, no PART_* and no fold publish can re-latch what the flight removes, any in-flight frame drains across one pump period), the `.catch` is deleted — the removal transit MUST be observed (`toBeHidden`, 3s) or the guard FAILS, then the pump resumes and the heal MUST re-latch (`toBeVisible`, 10s). A future change making the removal a no-op now fails the guard instead of passing the matrix vacuously.
- **Finding 4 (style — the stamp seam):** the BusyEntry write stamps through `stampBusyNow()` like every other BusyEntry write in the file.

Gate evidence for this leg: `npx vitest run` full suite green (2842 tests — 2838 + the 4 CB tests); `npm run typecheck` clean; `npm run lint` 0 errors; the e2e pair (instance pin + class matrix) 10/10; `make fmt-check` clean. Born-red for the remediation's own legs: CB-1's no-mirror assertion is red on the round-0 code by construction (the mirror ran per call — the finding's proof), and the deterministic guard fails if the removal stops landing.
