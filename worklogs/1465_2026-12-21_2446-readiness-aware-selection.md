# The selection flow is workspace-readiness-aware — store-and-apply or gate, with the phase surfaced (#2446)

2026-12-21 · branch `fix/2446-readiness-aware-selection` (worktree `/workspace/wt-2446`, off origin/main @ 0d4d8c772) · issue #2446 (owner-reported, the spec verbatim) · lane key `2446-readiness` · tsk-sought-kelp-pearls

## §1 The defect and the owner's spec

A selection made while the workspace is not ready failed with `{"error": "workspace not ready"}` — the action lost, the only feedback the post-failure `ChatHistoryErrorBanner`. The owner's spec (issue #2446, verbatim): (1) either STORE the selection (preserved + applied when ready) or NOT ALLOW it until ready (gated with the reason visible) — store-and-apply preferred where storable, gating the fallback; (2) a CLEAR INDICATOR of the workspace's state (the API's own `phase` vocabulary) rendered WHERE SELECTIONS HAPPEN, pre-emptively — not only after a failure.

## §2 The deep-dive enumeration (the selection flows that proxy into the workspace)

The 503's only producers are `resolveWorkspaceForAdapter` (`api/internal/handlers/proxy_adapter_crosscutting.go:56-64` — `{"error":"workspace not ready","phase","retryAfter":10}` + the `Retry-After` header) and the dev-preview arm (`dev_preview.go:185-192`). Every adapter-served route passes through it. The full route census (explorer sweep, verified first-hand where it mattered):

| Surface | Endpoint | Pre-fix state |
|---|---|---|
| Session selection → history load | GET `/sessions/:id/message` | the history query was ALREADY phase-gated (`activeWorkspaceId = isReady ? …`, ChatPage) — but a 503 that slipped through the race window stranded on the banner: no recovery, the `phase`/`retryAfter` discarded by the banner |
| Question picker | POST `/question/:requestID/reply` | readiness-BLIND: no gate, no phase, the error text post-failure |
| Permission picker | POST `/permission/:requestID/reply` | readiness-BLIND: same |
| Composer send | POST `/sessions/:id/prompt` | already retries 503 × 3 on the API's `retryAfter` (useChatStream) — not a selection, left as-is |
| Model selector | PUT `/workspaces/:id/model` | the API persists optimistically when the pod is down (models_handler) — but a failed set REVERTED the optimistic model (lost) and no phase rendered anywhere |
| Session create (picker/first-session) | POST `/sessions/new` | passes the resolve seam (`EnforceMaxActiveSessionsOnCreate`); its error arms already surface the server's class (D3) — the bind flow is the flow that CREATES readiness, deliberately NOT gated |
| Dev preview | GET `/workspaces/:id/dev-preview/*` | a direct browser navigation to the 503 page; the settings drawer already gates the link on `phase === "Active"` — left as-is |

**The readiness source decision:** NO new API surface. The 503's `phase` is consumable pre-emptively — `GET /workspaces/:id/status` serves the same CRD phase (`WorkspaceStatus.phase`), the user SSE stream's `workspace.phase` events invalidate that cache live (`useUserEventStream.ts:92-97`), and `useWorkspaceStatus` polls on a 3s cadence while transitioning. The new `useWorkspaceReadiness` hook is the ONE implementation of the readiness rule; `gateSelections` fires only on a KNOWN not-ready phase (an unknown/errored status never gates — the post-failure surfaces remain the fallback for genuinely failing workspaces).

## §3 The born-red pins (the #2416 discipline, first-hand A/B)

The six pin files were authored FIRST and run on the pre-fix tree; the implementation landed after. Run 1 (pre-fix tree, pins only):

```
Test Files  6 failed (6)
Tests  10 failed | 8 passed (18)
```

The ten RED (the born-red set):

- `ChatPage.2446.test.tsx` — pin A (lost-selection → apply-on-ready): the history 503 surfaces the phase AND self-heals on the API's own retryAfter; pin B × 2 (the Failed-phase panel; the Resuming panel vocabulary)
- `QuestionPrompt.2446.test.tsx` — the gated reply with the phase visible, selections stored
- `PermissionPrompt.2446.test.tsx` — the gated replies with the phase visible
- `ChatHistoryErrorBanner.2446.test.tsx` — the 503 readiness arm renders phase + retryAfter
- `ModelSelector.2446.test.tsx` — the indicator × 1 + the store-and-apply arm (the third file failed for a test-infra reason on the first attempt — a geometry-mock arity error, corrected before the implementation landed; re-verified red-then-green in the same A/B session)

The eight GREEN on the pre-fix tree (honest classification: REGRESSION GUARDS, not born-red claims) — the pre-existing store-and-apply gate (no doomed history request while the status reads not-ready; the selection applies on ready via the SSE-driven status flip), the ready arms, and the legacy-caller arms. The pre-existing `activeWorkspaceId` phase gate is pinned, not claimed as this landing's work.

Run 2 (the fix landed): **18/18 GREEN**, then the full frontend suite green (266 files / 2989 tests), `tsc --noEmit` clean, `eslint` clean on every touched file.

## §4 The implementation

- **NEW `frontend/src/hooks/useWorkspaceReadiness.ts`** — the shared readiness rule (§2).
- **NEW `frontend/src/components/workspace/WorkspaceReadinessIndicator.tsx`** — the presentational indicator: the phase verbatim + `data-testid="workspace-readiness-indicator"` + `data-phase`, null when Active/unknown. Safe inside every picker (no queries, no providers).
- **`ChatPage.tsx`** — the readiness panel renders for EVERY not-ready phase except Suspended (the pre-fix `isTransitioning` set covered only Pending/Creating/Resuming/Suspending — a Failed workspace showed a live composer over a dead pod); the panel carries `data-testid="workspace-readiness-panel"` + the indicator; the terminal-phase fallback copy never claims the wait is short ("Selections wait until the workspace is ready" vs the transitioning "This usually takes a few seconds"); the #2446 self-heal effect: a history 503 with a not-ready phase re-applies the stored selection on the API's own `retryAfter` (one bounded timer per error, ≤30s clamp); the question/permission prompts receive `workspacePhase` (props-down — the prompts stay provider-free).
- **`QuestionPrompt.tsx` / `PermissionPrompt.tsx`** — the gating arm: the reply buttons disabled + the indicator + the reason prose while not-ready; the handler guards; the selections stay stored in state; `workspacePhase` undefined keeps the legacy ungated behavior.
- **`ChatHistoryErrorBanner.tsx`** — the 503-with-phase readiness arm: the yellow recovering language, the phase verbatim (`workspace-readiness-phase`), "Resuming — retry in 10s", Retry still offered; the 503-WITHOUT-phase keeps the generic destructive arm (pinned).
- **`ModelSelector.tsx`** — the indicator beside the trigger (the phase where the selection happens); the failed set while not-ready STORES the choice (the optimistic model never reverts), the phase + honest toast render, and ONE bounded re-apply fires when the workspace becomes ready; a failure on a ready workspace keeps the honest revert.
- **`Sidebar.tsx`** — the workspace header row's plain-phase arm is the readiness seam: it carries `data-testid="workspace-readiness-indicator"` + `data-phase` (the composed shape after the orchestrator's handoff completion — the phase vocabulary stays in place above the session picker, so the picker's selections happen under the phase; the #2092 bindBlocked branch untouched, the blocked hint stays the honest state there, never "Creating"). The row's `activating` spinner (dropped in the handoff's cleanup) is restored in this landing's docs commit — the activate feedback is not this story's to lose.
- Conscious pin updates (the pins' own documented discipline): `ChatPage.hookcount.test.tsx` EXPECTED_HOOK_CALLS 84 → 85 (the self-heal useEffect — the pin exists to force exactly this conscious bump), `ChatPage.test.tsx`/`ChatPage.activate.test.tsx` headline assertions scoped (`/workspace is resuming/i`) since the panel now renders the phase twice (headline + indicator), `ChatHistoryErrorBanner.wiring.test.tsx`'s real-503-body arm updated to the required behavior (the phase visible, the recovering arm) with the no-phase → generic arm pinned separately in the .2446 file.

## §5 The concurrent-lane observation (shared worktree)

Mid-session, ANOTHER lane's uncommitted work appeared in this worktree (api/internal/handlers/proxy*.go, router_sessions_new_limit_test.go, a NEW router_sessions_new_readybind_test.go, HarnessPickerDialog.tsx/.test.tsx, Sidebar.harness.test.tsx — an API-side sessions/new ready-bind + harness-picker phase arm). My `git stash`/`stash pop` cycle cycled their files; the diff verified intact afterward (no data loss). Their lane's composition: their harness-picker phase arm and mine are complementary (their test "picker renders the workspace's phase pre-emptively" is GREEN with both changes present). This landing commits ONLY its own files — their api/ + HarnessPickerDialog + Sidebar.harness.test.tsx changes stay out of my commits. COORDINATE.md records the shared-worktree fact so the merge lane sees both claims.

## §6 Verification

- `npm run test` (full frontend): **266 files / 2989 tests, 0 failures** (run at 05:02, post-fix, both lanes' tree state included).
- `npm run typecheck` (tsc --noEmit): clean. `npm run lint`: 0 errors; 0 warnings on every touched file (the repo's pre-existing generated-file warnings untouched).
- The earlier full-suite run showed 66 file-level failures with only 3 test failures — traced to the concurrent lane's mid-flight edits plus parallel-load flakiness; the clean re-run after both lanes settled is the recorded truth (§6's numbers).
- The composed HEAD (the orchestrator's disclosed handoff commits e3a6b0357 / 1183ccc2e — the lane's session-authored work committed whole — and cba7e85e7 — the Sidebar seam's completion): re-verified first-hand at HEAD — the 6 pin files + every touched suite (11 files / 75 tests) GREEN, `tsc --noEmit` clean, `eslint` clean on the touched files. The handoff commits carry this lane's frontend work verbatim (verified by inspecting both stats before this landing's remaining docs commit: every file authored here is present, the api/ bind-gate rework is the sibling lane's own).

## §8 The landing record (post-merge)

- **PR #2448 MERGED** (squash `24c201728` on main) carrying BOTH consolidated legs — the sibling lane's api sessions/new ready-bind and this lane's selection flow — with the AI reviewer APPROVED on the exact merged head `625643004` (the review job: run 50733840106, 14m34s).
- **The merge carried two residuals, both owned and fixed:**
  1. The Frontend e2e job went RED on the merged SHA (run 50733839755, job 156553875915 — "Playwright e2e (mocked backend)", the only failing step; unit + typecheck passed): `tests/e2e/history-error-banner.spec.ts`'s 503 arm still pinned the PRE-#2446 contract ("the red error state from API fields only"). The spec is updated to the required behavior (the readiness arm: the phase verbatim + the API's own retry hint, byte-consistent with the wiring unit test).
  2. The AI review's style finding: the duplicated `#2446` apply-on-ready `useEffect` in ModelSelector (unreachable dead code — the identical-guard effect declared first is the composed winner). Removed.
- **The merge-correctness leg: PR #2450** (`fix/2446-readiness-followups`, rebased off the squash; commits cf65c7b2a + 7200d9147). Verified on the rebased head: the full frontend suite 2989/2989 green, `tsc --noEmit` clean, the touched e2e spec 2/2 green locally (chromium, mocked backend).
- This worklog was numbered **1465** by the post-merge renumber bot (bc9023f85); the born-red evidence chain (§3) and the deep-dive record (§2) are the story's permanent verification record.
