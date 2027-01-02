# Worklog: deflake ChatPage.composer-history "empty history"

Story `tsk-arctic-factory-hauls`. PR #2766. Seen on PR #2738, where the Frontend
job needed 2 reruns for this test.

## Diagnosis: the mount sequence

The test used `findByPlaceholderText("Type a message...")` (1 s default) and
then waited for the textarea to be enabled. The placeholder is not a readiness
signal. A temporary probe in the test showed that ChatPage mounts the composer
**three times** in this scenario:

1. **Before `getStatus` resolves:** `isReady` is false, so the history query is
   disabled and `historyLoading` is false. ChatView renders, with an
   **enabled** composer, next to `workspace-readiness-panel`. The probe logged
   `disabled=false panel=true historyCalls=0`.
2. **Status resolves to Active:** the history query starts. ChatView is replaced
   by the spinner and the first composer unmounts.
3. **The history query settles:** a fresh ChatView and composer mount.

The node the old test found in step 1 was not the final composer. Once the page
was ready, the probe logged `same node=false connected=false`. Both old waits
could pass on the temporary node, and under CI load the 1 s default could also
run out partway through the sequence.

## Fix (test only)

- The test waits until the readiness panel is gone **and**
  `messagesApi.getHistoryPage` has been called. This wait has an explicit
  `timeout: 5_000`, with a comment explaining that the sequence takes several
  full ChatPage re-renders. The test timeout is 10 s.
- Then it awaits the promise that `getHistoryPage` returned, binding the mock
  result to a checked local first because of `noUncheckedIndexedAccess`.
- Then it waits for the enabled composer. Only then does it type.
- No sleeps.

## Product code

Unchanged. Rendering a composer before the workspace is Active, next to the
readiness panel, looks deliberate. It is not the bug, so it stays.

## Verification

- 50 fresh `vitest --run` runs of the file, 4 in parallel for CPU contention:
  50/50 `Tests 3 passed (3)`.
- `npx tsc --noEmit` (the CI `typecheck` script) and eslint are clean.

The first revision of this PR missed the TS2532 error. I had checked it with
`tsc -p tsconfig.app.json`, which does not reach this file, instead of the
`typecheck` script that CI runs.
