# Worklog: Mobile sidebar drawer 90vw width

**Date:** 2026-12-27
**Session:** Make the mobile sidebar drawer cover 90% of the viewport width (task tsk-silver-column-stencils)
**Status:** Complete

---

## Objective

On mobile, the open sidebar covered roughly 50–65% of the screen: a fixed 256px drawer (192px in PortalLayout). Make it 90% of the viewport width, keep the 10% backdrop strip tappable to close the drawer, and leave the desktop layout as it is.

---

## Work Completed

### Drawer width (`SidebarDrawer.tsx`, `useCollapsibleSidebar.ts`)
- Added `MOBILE_DRAWER_VW = 90`. On mobile, `SidebarDrawer` now renders `style={{ width: "90vw" }}` instead of `${sidebarWidth}px`.
- `useCollapsibleSidebar` no longer takes a `sidebarWidth` option. `sidebarWidth` is now `round(innerWidth * 0.9)` and is recomputed on `resize`. The swipe hook (`useSwipeableSidebar`) uses it for its translate, opacity and settle-threshold math, so dragging still matches the drawer's real width.
- `PortalLayout` dropped `PORTAL_NAV_WIDTH = 192`. Its desktop class `relative w-48 shrink-0` is unchanged.

### Sidebar content (`Sidebar.tsx`)
- The `<aside>` had `style={{ width: "16rem" }}` and `max-w-96`, so it would not have filled a 90vw drawer. On mobile (`useIsMobile()`) it now uses `w-full` with no resize handle or inline width. The desktop branch keeps the exact previous classes and `16rem` width.

### Backdrop
- The overlay is unchanged: `fixed inset-0 z-30`, `pointer-events-auto` when open, `onClick → setOpen(false)`. The drawer is `z-40` and only 90vw wide, so the right 10% strip hit-tests to the overlay.

---

## Key Decisions

- **No max-width clamp.** The task said to keep a max only if one already existed. The mobile drawer had a fixed px width and no max (the `max-w-96` on `<aside>` belonged to the desktop column), so the mobile path has no clamp. Mobile is `max-width: 767px` per `useIsMobile`, so 90vw is at most about 690px.
- **CSS `vw` is the source of truth, px is derived.** Rendering `90vw` avoids a render-time mismatch. The px value exists only for the gesture math.

Assumptions and how they were checked:
- The only callers of `useCollapsibleSidebar` are AppShell and PortalLayout. Verified by grep; neither passes `sidebarWidth` after this change, and `tsc --noEmit` passes.
- The desktop layout is untouched. Verified by tests that pin desktop `resize-x`, `max-w-96` and `16rem` on `<aside>`, and no inline width plus `desktopClassName` on `SidebarDrawer`.

---

## Blockers

None.

---

## Tests Run

- `npx vitest run` on SidebarDrawer, Sidebar, AppShell, useCollapsibleSidebar and PortalLayout tests: 5 files, 89 tests passed.
- I reverted only the source files and kept the new tests: 4 tests failed (the 90vw style, the `w-full` aside, and the px width at 390 and 600). This shows the pins fail on the old value.
- `npm run typecheck`: exit 0. `eslint` on the touched dirs: exit 0.
- Playwright `tests/e2e/sidebar-gesture.spec.ts` (new 90vw geometry and 10% backdrop-tap test) was not run locally because no chromium is installed in the workspace. It runs in CI (`ci.yml` `npx playwright test`).

---

## Next Steps

None after merge.

---

## Files Modified

- frontend/src/hooks/useCollapsibleSidebar.ts
- frontend/src/hooks/useCollapsibleSidebar.test.tsx
- frontend/src/components/layout/SidebarDrawer.tsx
- frontend/src/components/layout/SidebarDrawer.test.tsx
- frontend/src/components/layout/Sidebar.tsx
- frontend/src/components/layout/Sidebar.test.tsx
- frontend/src/components/layout/PortalLayout.tsx
- frontend/src/components/layout/AppShell.test.tsx
- frontend/tests/e2e/sidebar-gesture.spec.ts
- worklogs/NNNN_2026-12-27_mobile-sidebar-90vw-width.md
