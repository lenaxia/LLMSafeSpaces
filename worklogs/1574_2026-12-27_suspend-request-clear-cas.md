# Worklog: clearSuspendRequest compare-and-swap (audit L5)

**Date:** 2026-12-27
**Session:** Triage of coverage-audit latent defect L5 (`test-audit/01-matrix.md` §7.1b) — reproduce, then fix.
**Status:** Complete

---

## Objective

Confirm or refute L5: "`clearSuspendRequest` clears `Spec.Suspend` whatever its
current value, so a user request written between the consume and the clear is
lost." If real, reproduce and land the minimal fix.

---

## Work Completed

### Confirmation (code read)

- `controller/internal/workspace/suspend_request.go:32-45` (pre-fix): re-fetches
  the workspace and sets `Spec.Suspend = nil` for any non-nil value; the
  `RetryOnConflict` loop makes it worse — a conflict caused by the owner's
  newer write re-fetches and clears THAT value.
- Consumers: `phase_active.go:41-50` (&true → Suspending → clear),
  `phase_suspend.go:171-181` (&false → Resuming → clear), `phase_suspend.go:85`
  (pre-Active &true → Suspended → clear). Each commits the phase transition
  with `Status().Update` first, so the window between the consume and the
  clear's re-fetch is real.
- Writers: the API's suspend/resume (`api/internal/services/workspace/
  workspace_service.go:931-941, 1983-1997`) are phase-guarded, not "at any
  time": suspend writes `&true` only when the workspace is Active (a no-op at
  Suspended/Suspending, a 409 otherwise), and resume writes `&false` only when
  it is Suspended (a no-op at Active, a 409 otherwise). The API-reachable
  window is the pre-Active suspend: `suspendFromPreActive` commits Suspended,
  the owner's resume writes `&false` because the workspace now reads
  Suspended, and the clear erased it. Direct CRD writers (kubectl, operators)
  can hit every variant.

### Reproduction (red)

`controller/internal/workspace/suspend_request_lost_update_test.go`: a fake
client interceptor performs the owner's write at the clear's re-fetch.
- Suspended + `&false` → `handleSuspended` → owner writes `&true` in the window
  → pre-fix `Spec.Suspend` ends nil (suspend lost; workspace resumes).
- Active + `&true` consumed → owner writes `&false` → pre-fix nil (resume lost).

`TestSuspendRequest_NewerRequestDuringClearConflictPreserved` (review r1)
drives the 409 path: the owner's write lands after the clear's CAS Get saw the
consumed value and before its Update, which is rejected with
`apierrors.NewConflict`. The retry must re-fetch, see the newer value, and
issue no clearing Update. Born red: with the value check moved out of the
`RetryOnConflict` closure (a one-shot pre-check, the closure clearing blindly)
both subtests FAIL — the retry issues a clearing Update and the newer request
ends nil.

### Fix (green)

`clearSuspendRequest` now compares the fresh value with the consumed value
(`workspace.Spec.Suspend` as the caller acted on it) and clears only on a
match; a different value is left for the next reconcile. A nil consumed value
is a no-op. The Update keeps the fresh resourceVersion, so a write after the
re-fetch still 409s and re-checks.

---

## Key Decisions

- **Compare by value, not resourceVersion of the consumed copy.** The phase
  transition's own `Status().Update` bumps the RV, so the consumed copy's RV
  never matches; the value is the request identity that matters. A repeat of
  the SAME request (double-click) is cleared — idempotent, nothing lost.
- **No signature change.** Every caller passes the workspace it consumed, and
  its `Status().Update` only succeeds when the stored spec equals what was read
  (RV match), so `workspace.Spec.Suspend` is the consumed value at the call.
- `TestClearSuspendRequest_NonExistentReturnsError` now seeds a consumed value
  (with nil it is a no-op and never reaches the Get it pins).

---

## Blockers

None.

---

## Tests Run

- Red: `go test -run TestSuspendRequest_UserRequestDuringClearNotLost
  ./controller/internal/workspace/` on the pre-fix helper → both subtests FAIL
  (`Expected value not to be nil`).
- Red (r1): value check moved out of the retry closure →
  `TestSuspendRequest_NewerRequestDuringClearConflictPreserved` both subtests
  FAIL (`Should be zero, but was 1` clearing Update; `Expected value not to be
  nil`).
- Green: `go test -count=1 ./controller/internal/workspace/` → ok.

---

## Next Steps

- M3 WorkspaceLifecycle TLA+ story: `NEG_BlindClearSuspend` → `NoLostSuspendRequest`.

---

## Files Modified

- `controller/internal/workspace/suspend_request.go`
- `controller/internal/workspace/suspend_request_test.go`
- `controller/internal/workspace/suspend_request_lost_update_test.go` (new)
- `CHANGELOG.md`
- `worklogs/1574_2026-12-27_suspend-request-clear-cas.md` (new)
