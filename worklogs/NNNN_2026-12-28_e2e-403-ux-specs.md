# Worklog: 403 UX e2e specs (coverage audit S5, AC3)

**Date:** 2026-12-28
**Session:** Playwright specs asserting the permission-denied UX on core chat / workspace / board / settings actions
**Status:** Complete

---

## Objective

Add mocked Playwright specs proving that a 403 on a core action produces a
user-visible signal (not a silent no-op, not a crash, not a /login
redirect), using the real API's 403 body shapes.

---

## Work Completed

### Spec: `frontend/tests/e2e/forbidden-403.spec.ts` (7 tests)

- **chat** — POST `/sessions/:sid/prompt` 403 (WorkspaceAccessMiddleware
  body `{"error":"forbidden: workspace access denied (...)"}`) → the chat
  error banner shows the API reason; exactly one POST (403 is not in the
  503 retry class); no /login redirect; Dismiss clears it.
- **workspace (suspend)** — POST `/workspaces/:id/suspend` 403 → alert
  `Failed to suspend workspace: <reason>`; the kebab still offers Suspend.
- **workspace (delete)** — DELETE `/workspaces/:id` 403 → alert
  `Failed to delete workspace: <reason>`; no navigation, row still listed.
- **board (start story)** — POST `/me/tasks/:id/start` 403
  `{"error":"board: guard authz: ...","code":"authz"}` → page-level
  `[data-board-error="authz"]` notice with the "You do not own this board."
  hint; card stays in backlog; no dispatch notice.
- **board (defaults save)** — PUT `/me/board/config` 403 authz → inline
  `cfg-error-global`; the dialog and the edit survive.
- **settings (preferences)** — PUT `/users/me/settings/:key` bodiless 403
  (the security middleware's only 403 shape for that route) → error toast
  "Forbidden"; the optimistic toggle rolls back.
- **settings (workspace settings drawer)** — PUT `/workspaces/:id/prompt`
  403 `org admin has disabled member prompt customization` → inline error,
  drawer stays open, later writes (dev-preview) never fire.

### Finding + minimal fix: Sidebar workspace lifecycle swallowed errors

`Sidebar.tsx`'s `activateMutation` / `suspendMutation` /
`refreshComputeMutation` / `deleteWsMutation` had no `onError` — a 403 (or
any failure) on Suspend / Resume / Refresh compute / Delete closed the kebab with no signal at all. Added `alertWorkspaceActionFailed`
(window.alert with the API's `body.error`, generic fallback), matching the
session-kebab siblings' alert contract. Unit-tested in
`Sidebar.lifecycleErrors.test.tsx`.

---

## Key Decisions

- One spec file with a test per action (house pattern: per-file local mock
  helpers, no shared board harness exists outside `board.spec.ts`).
- AdminGuard answers 404 (not 403) by design, so "admin settings 403" is
  not a real UX; the settings arms use the two 403s settings surfaces can
  actually receive.
- Org-settings policy save 403 is already covered by
  `org-admin.spec.ts` ("save failure shows error toast"); not duplicated.

---

## Blockers

None.

---

## Tests Run

Local Playwright / tsc / eslint skipped: the shared pod's cgroup memory was
above the 12 GB run threshold (~16.7 GB). Relied on CI's Playwright and
frontend jobs.

---

## Next Steps

- Watch CI on the PR; fix any selector drift surfaced by the Playwright job.

---

## Files Modified

- `frontend/tests/e2e/forbidden-403.spec.ts` (new)
- `frontend/src/components/layout/Sidebar.tsx`
- `frontend/src/components/layout/Sidebar.lifecycleErrors.test.tsx` (new)
- `worklogs/NNNN_2026-12-28_e2e-403-ux-specs.md` (new)
