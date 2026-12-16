# Worklog: the REV-2 harness-behavior contract recovery (#2388)

Task `tsk-robust-kelp-endures` (epic `prj-ethereal-porcupine-endures`),
issue #2388. This session did not author the document — it RECOVERED it
from the durable sandbox state and landed it, byte-faithful.

## The loss (the contract's own failure class, realized)

The worker had completed the REV-2 restoration — the iterated document
(7 in-session review rounds, the in-tree-verified capability registry,
the traceability rows re-pointed to shipped citations), committed as
`8e8e1c970` ("restore the fleet's REV-2 contract … supersedes the
orchestrator's same-day B1–B11 rewrite"), then reset onto main and
re-applied the restoration as an uncommitted +404/−110 modification —
when the 2026-12-16 platform wedge killed the turn mid-verification
(repolint aborted mid-run; the session stranded busy). The durable
sandbox survived; the work did not reach the repo.

## The recovery (first-hand, no rewrites)

1. The wedge was unwedged by pod recreation (auto-resume + stranded-state
   convergence — the recovery nets this contract's B0/B7 rows describe).
2. The uncommitted document was pulled from
   `wt-harness-behavior-spec/docs/harness-behavior-contract.md`
   (mtime 2026-12-16 23:20, 81,376 bytes) through the agentd
   script-exec seam (the workflow node-execution path), base64-fenced,
   and reassembled host-side.
3. **Byte-faithfulness verified by diffstat:** transplanted onto current
   `origin/main` (17cbb685c), the file reproduces the sandbox's recorded
   diff exactly — `1 file changed, 404 insertions(+), 110 deletions(-)`.
4. The reflog trail (`8e8e1c970` → reset → the uncommitted M) was read
   in-worktree to confirm the artifact is the restoration head, not an
   intermediate edit.

## What lands

- `docs/harness-behavior-contract.md` — the REV-2 document as recovered.
  The header carries the owner's 2026-12-16 ARCHITECTURE DIRECTIVE: the
  behaviors enumerated harness-agnostically — ONE list, interface-level
  assertions (§2); capability differences as flags (§1.3); the matrix is
  harness × behavior (§3), not per-harness test files; the executable
  suites implement it (§6). It supersedes the #2381 B1–B11 text on main.

## Not done here (deliberately)

- The executable-suite conformance work (the document's §6) — that is
  the epic's remaining stories, not this restoration.
- Any content edit to the recovered document: a restoration that edits
  is not a restoration. The review lane owns content findings.

## The one content edit the review lane forced (round r1)

The AI review of the landing head found the recovered document's
`delivery.async_queue` absence citing **#1959 as "the CLOSED SEV1"** at
three sites (:73, :111, :359) — but the repo's own pins attribute that
SEV1 to **#755** (`pkg/agent/opencode/adapter.go:556`, the DEPRECATED
SendAsync comment; `api/internal/app/board_worker_comms.go:27`), with
#1959 the root-cause trigger. The worker's own review-r0 round had
already made this exact re-point (per the sandbox reflog); the
uncommitted restoration predated it. Re-pointed the three sites to the
`adapter.go:556` convention: #755 primary, #1959 kept as the paired
root-cause reference. Four sites total now read `#755`-primary
(:73, :111, :150, :359).

