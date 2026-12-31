# Worklog: contract stream — every subscriber's first frame is a snapshot

**Date:** 2026-12-30
**Session:** tsk-senior-yacht-speeds. Late contract-stream subscribers (a second tab or device) never got a snapshot, so the owner's "phantom question" showed only as a read-only transcript card.
**Status:** Complete

---

## Objective

Every `/contract-events` subscriber, including one that joins an upstream
another tab already holds, must get a stamped snapshot as its first frame.
Concurrent joiners must coalesce into one re-snapshot. The browser must stop
looping silently when it never gets seeded.

---

## Work Completed

### Root cause

`contractstream.Manager` keeps one pod upstream per workspace. The pod sends
its snapshot only as the first frame of a connection, and the manager fanned
it out to whoever was attached at that moment. A later `Subscribe`
(`created=false`) got deltas first. `useContractStream` treats a delta-first
stream as a protocol break and reconnects immediately, back into the same held
upstream, so it looped forever. The fold never seeded, and `pendingInputs`,
busy and streaming state were all dead. Prod (v0.44.83): 4 of 166
`/contract-events` connections started with a snapshot.

### Server re-snapshot (`api/internal/services/contractstream/manager.go`)

- Each subscriber has a `seeded` flag. `fanout` skips non-snapshot frames for
  a subscriber until it has been sent a snapshot.
- `add()` on a seeded connection does a non-blocking send on `resnap` (cap 1).
  `runOnce` selects on it and returns `true`; `run` reconnects with no 1s
  pause. The new snapshot goes to every current subscriber.
- Coalescing: `runOnce`'s deferred `takeResnap` marks the connection unseeded
  and drains `resnap` under `w.mu`. A snapshot fanout also drains a pending
  request.
- Package doc and the `Resync` comment now state the real guarantee.

### Client backoff (`frontend/src/hooks/useContractStream.ts`)

- A delta-first connection reconnects after 250ms·2^(n-1), capped at 30s, and
  ignores frames while waiting.
- After 5 consecutive tries it logs `contract-stream.unseeded` (wsLog +
  console.warn) once per streak.
- A snapshot resets the backoff. A connection opened another way (resync,
  server close) supersedes a pending retry.

### Handler test seam (review round 1)

- `TestContractEvents_SSEWireSnapshotFirst` hung under `-count>1`. The
  package-level `sync.Once` behind `SetContractStreamManagerForTest` handed
  iteration 1's drained manager to iteration 2, and the test's non-deferred
  `cancel()` let a failed assertion deadlock `t.Cleanup(srv.Close)`.
- The manager now lives on the handler (`ProxyHandler.contractStream`,
  `contractStreamState`), and the test defers `cancel()`.

### #2325 verdict

#2325's fix (the fold busy leg plus the lease re-latch) assumed the fold is
re-delivered snapshot-first to every returning viewer. That held only when the
returning ChatPage was the sole subscriber: click-away unmounts the hook, and
click-back re-subscribes as a late joiner if another tab or device holds the
upstream. #2325's fix stands. This change makes its fold leg work in the
multi-tab/multi-device case, so #2325 does not need reopening.

---

## Key Decisions

- **Re-snapshot the shared upstream, not one upstream per subscriber.**
  Per-subscriber upstreams would undo D1-B (one pod Events stream per
  workspace, scale-to-zero) and multiply pod load by the number of tabs. The
  client already takes a mid-stream snapshot as a re-seed (the reseed path),
  so existing subscribers are fine with it.
- **Coalesce on the seeded flag.** A request is only sent while the connection
  is seeded, and it is consumed under the same lock that clears the flag. Every
  joiner up to the next snapshot shares one reconnect, so a burst of N joiners
  can't cause a storm.
- **Per-handler manager.** Production builds exactly one `ProxyHandler`
  (`internal/app/app.go`), so moving the manager from a package global to the
  handler changes nothing there and makes the handler tests repeatable.

---

## Blockers

None.

---

## Tests Run

- `go test -race -count=20 ./internal/services/contractstream/` passes. The
  three new manager tests fail against the old manager (verified by swapping
  in origin/main's `manager.go`).
- `go test -race -count=5 -run 'TestContractEvents|TestContractStream' ./internal/handlers/`
  passes. Before the seam fix it timed out at `-count=2`.
- `go test -race -count=3 -run MCP ./internal/server/` passes (it shares the
  injected manager).
- `golangci-lint run ./internal/services/contractstream/...` reports 0 issues.
- `npx vitest run` passes: 286 files, 3201 tests, including the two new hook
  tests (backoff schedule, single diagnostic, cap, reset on snapshot).

---

## Next Steps

- After 0.44.84 deploys, check prod `/contract-events` connections: nearly all
  should start with a snapshot (they were 4/166 on 0.44.83).
- Any `contract-stream.unseeded` line in a browser console means an upstream
  isn't re-snapshotting. Start in `contractstream.Manager.runOnce`.

---

## Files Modified

- `api/internal/services/contractstream/manager.go`
- `api/internal/services/contractstream/manager_test.go`
- `api/internal/handlers/proxy.go`
- `api/internal/handlers/proxy_contract_stream.go`
- `api/internal/handlers/proxy_contract_stream_test.go`
- `frontend/src/hooks/useContractStream.ts`
- `frontend/src/hooks/useContractStream.test.tsx`
- `CHANGELOG.md`
- `worklogs/NNNN_2026-12-30_contract-stream-late-joiner-snapshot.md`
