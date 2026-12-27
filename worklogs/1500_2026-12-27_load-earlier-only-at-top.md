# Worklog: Load-earlier bar only at top of history

**Date:** 2026-12-27
**Session:** Board task tsk-swarthy-sturgeon-strolls — the "Load earlier messages" bar was pinned over the conversation at every scroll position.
**Status:** Complete

---

## Objective

Show the "Load earlier messages" affordance only when the reader has scrolled all the way up to the oldest loaded message AND older messages exist; hide it otherwise. Visibility change only — no infinite scroll.

---

## Work Completed

### Root cause

`frontend/src/components/chat/MessageList.tsx` rendered the bar whenever `hasOlderMessages` (ChatPage → react-query `hasNextPage`) was true, with `sticky top-0`, so it stayed on screen everywhere. The sticky treatment came from PR #441 (discoverability) and was pinned by `MessageList.test.tsx` "button container is sticky at top of scroll viewport".

### Fix (`MessageList.tsx`)

- New `atTop` state derived from `scrollRef`: `scrollHeight <= clientHeight || scrollTop <= 8` (`TOP_THRESHOLD`). A list too short to scroll counts as at-top.
- Recomputed on: every `scroll` event (including programmatic ones — unlike `checkIfAtBottom`, a snap-to-bottom or prepend re-anchor must hide it too), a `ResizeObserver` on the viewport and its content wrapper, and a layout effect on content changes that runs after the snap/anchor layout effect (so it reads the settled scrollTop before paint).
- Button renders only when `hasOlderMessages && atTop`; the `loadingOlder` spinner branch is unchanged.
- `sticky`/backdrop classes dropped. The anchor element is now a fixed-height (`h-14`) slot reserved whenever `hasOlderMessages` is true; its contents toggle. This keeps the content height constant when the button appears/disappears, so toggling never shifts the transcript or interacts with browser scroll anchoring (which could otherwise push scrollTop across the threshold and flicker the bar). The slot is in normal flow at the very top, so it is only on screen when the reader is near the top anyway.
- Prepend scroll-anchoring (`prevFirstIdRef`/`prevScrollHeightRef` layout effect) untouched.

### Tests (`MessageList.test.tsx`)

- PR #441 discoverability block: kept placement test (button is first interactive element inside the log) and the a11y accessible-name test; replaced the sticky pin with "anchor is no longer sticky"; kept the no-older-history test.
- New block "load-earlier visibility": hidden when scrolled away (RED on old code), threshold 9px hidden / 8px shown, shown after scrolling back to top, hidden at top with no older history, shown for a short non-scrollable list (no scroll event — content-change recompute), hidden after a mount-style snap to bottom, spinner unchanged, and an end-to-end load: at top → spinner → prepend re-anchors to 500px → bar hidden.

---

## Key Decisions

- **Reserved slot instead of conditional mount of the whole bar.** Assumption: inserting/removing ~56px at the top of a scroller while the reader is within 8px of the top shifts content and, in browsers with CSS scroll anchoring, can adjust scrollTop past the threshold → toggle loop. Not empirically reproduced in a real browser in this session (jsdom has no layout); the reserved slot removes the possibility rather than relying on it not happening.
- **Spinner shows regardless of `atTop`** while `loadingOlder` — preserves the previous spinner contract; the slot is at the top of flow so it is only visible near the top.
- **`atTop` initial `true`**: corrected in a layout effect before paint. Verified by the "snapped to the bottom" test (scrollTop 1000 → hidden).

---

## Blockers

None.

---

## Tests Run

- `cd frontend && npx vitest run src/components/chat/MessageList.test.tsx src/pages/ChatPage.test.tsx` → 2 files, 84 tests passed.
- Old-code check (fix stashed, new tests kept): `-t "load-earlier visibility"` → 5 failed / 3 passed (the "scrolled away", threshold, back-to-top, snap, and post-load cases fail; the no-history, short-list and spinner cases pass on both, as expected).
- `npm run typecheck` → clean. `npx eslint` on both files → clean.
- Review r1 (PR #2542): added a real-browser e2e pin in `frontend/tests/e2e/composer.spec.ts` (hidden after mount snap-to-bottom, shown at top, hidden mid-list, re-anchor after load keeps `NEW-0` in viewport and hides the bar while older history remains, shown again at new top). Corrected the origin citation from #440 to PR #441. Chromium is not installed in the sandbox and pod memory was above the 3.0e9 local-vitest gate, so r1 relies on CI for vitest + e2e; `tsc --noEmit` (includes `tests/e2e`) and eslint on all three files are clean locally.
- Observed: `#1720 r3 … fresh session` timed out (waitFor 1000ms) in full-file runs while sibling lanes were loading the pod; it reproduced identically on unmodified `origin/main`, passed in isolation, and passed 3/3 full-file runs once load dropped. Pre-existing timing sensitivity, not caused by this change.

---

## Next Steps

- Orchestrator: review/merge the PR. Optional follow-up if desired: harden `#1720 r3` against CPU contention (longer waitFor timeout).

---

## Files Modified

- `frontend/src/components/chat/MessageList.tsx`
- `frontend/src/components/chat/MessageList.test.tsx`
- `frontend/tests/e2e/composer.spec.ts`
- `worklogs/1500_2026-12-27_load-earlier-only-at-top.md`
