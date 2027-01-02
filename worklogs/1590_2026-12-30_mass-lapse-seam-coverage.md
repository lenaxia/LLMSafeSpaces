# Worklog — mass-lapse chaos test covers every board surface (test-audit S2)

Lane: `tsk-suave-textile-paints` (test-audit 01-matrix.md §8 S2, gap 1).
Follow-up to #2579 (merged 39bb16e79). That review found the chaos test
probed only the `/api/v1/me/*` REST projection: 49 routes in main run
52702111145.

## What was missing

- `newMassLapseRouter` wired only `RouterConfig{BoardHandler}`. So none
  of the pod-identity agent/MCP seam at `/internal/v1/automation/board/*`
  (router.go:1441-1509) was registered. That is the surface every live
  worker hits during a mass lapse.
- `/api/v1/internal/workspaces/:workspaceID/board-pending`
  (router.go:1342) was not registered either.
- Routes were selected by four hard-coded path prefixes. A board route
  under any other prefix was silently skipped.

## Change

- The router now wires `PodAutomationHandler` (board service, presence,
  generation and subscription stores, the same as app.go's
  SetBoardService block) and `InternalBoardPendingHandler`. Both use the
  same MaxConns=4 pool the reconciler sweeps on. Only the identity layer
  is stubbed: a k8s-fake TokenReview answers as the bystander
  workspace's service account, and the internal shared secret is set.
- Routes are selected by handler family. The test fails if a route whose
  path contains `board` is served by another handler, or if a family
  registers no routes.
- `:id` binds by the segment before it, on every prefix. `:workspaceID`
  has a template.
- On the quiet pool, one canary route per family must answer 200, so
  identity drift cannot turn the new legs into fast 401/403 responses
  that test nothing.

## Evidence

- PR #2732, secrets-integration run 52716381853: 98 board routes × 4
  rounds per shape, all three shapes PASS. No route returned 5xx on the
  quiet pool. Every route answered well within the 2s bound.
