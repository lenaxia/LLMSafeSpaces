# Worklog — disk recovery strip: fold negligible rows, Free-now reachable on mobile

Lane: `tsk-glassy-larkspur-prosper`. Owner report 2026-12-30: on a phone the
"Review what can be freed" table was so long that the **Free … now** button
could not be reached; 0-byte / tiny rows were noise.

## Change (frontend only, no API change)

- `frontend/src/components/workspace/DiskRecoveryStrip.tsx`
  - `NEGLIGIBLE_ROW_BYTES = 100 * 1024` (KiB, matching `formatBytes`). A row
    whose shown figure (`bytesFreed` for `freed`, else `bytes`) is below it
    is folded; `refused` / `error` rows are never folded (they explain
    failures). A muted "N small items hidden (total X)" line with a
    show/hide toggle sits under the table; the toggle resets on every run
    and on a workspace switch.
  - Reclaimable total and the Free-now amount still include folded rows.
  - The action row (Free-now + target note, or the "Freed X" line) renders
    ABOVE the table; the table lives in a `max-h-[50vh] overflow-y-auto`
    container.
- `DiskRecoveryStrip.test.tsx`: fixtures moved to MB scale; a new describe
  block pins folding, the 100 KB boundary, always-visible refused/error,
  the toggle and its resets, unchanged button amount, DOM order + scroll
  container, and bytesFreed-based folding of freed reports.

## Verification

- `vitest run` — full frontend suite green.
- 375×667 headless Chromium against a throwaway harness (48 rows): button
  at y≈58 px, table scroll box 333 px (50vh), summary line in view.
