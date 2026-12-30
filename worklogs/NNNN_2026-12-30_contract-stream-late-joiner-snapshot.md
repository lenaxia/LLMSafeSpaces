# Worklog — contract stream: every subscriber's first frame is a snapshot

Lane: `tsk-senior-yacht-speeds`. Found 2026-12-30 while chasing the owner's
"phantom question": a live question form that ChatPage showed only as the
read-only transcript card.

## Root cause

`contractstream.Manager` keeps one pod upstream per workspace. The pod sends
its stamped snapshot only as the first frame of a connection, and the manager
fanned it out to whoever was attached at that moment. A later `Subscribe`
(a second tab or device, or a ChatPage remount while another tab held the
upstream) got deltas first. `useContractStream` treats a delta-first stream as
a protocol break and reconnects immediately, back into the same held upstream,
so it looped forever and the fold never seeded. With no fold, `pendingInputs`,
busy and streaming state were all dead. Prod (v0.44.83): 4 of 166
`/contract-events` connections started with a snapshot.

## Change

- `api/internal/services/contractstream/manager.go`
  - Chosen fix: re-snapshot the shared upstream, not one upstream per
    subscriber. One upstream per subscriber would undo the D1-B design
    (one pod Events stream per workspace, scale-to-zero) and multiply pod
    load by the number of tabs. The client already takes a mid-stream
    snapshot as a re-seed (the reseed path), so existing subscribers are
    fine with it.
  - Each subscriber has a `seeded` flag. Non-snapshot frames skip a
    subscriber until it has been sent a snapshot, so a late joiner never
    sees a delta first.
  - `add()` on a seeded connection does a non-blocking send on `resnap`
    (cap 1). `runOnce` selects on it and returns `true`; `run` reconnects
    with no 1s pause.
  - Coalescing: `runOnce`'s deferred `takeResnap` marks the connection
    unseeded and drains `resnap` under `w.mu`. Joiners after that don't
    signal and get the next snapshot. A snapshot fanout also drains a
    pending request. N concurrent joiners cause at most one reconnect.
  - Package doc and the `Resync` comment now describe the real guarantee.
- `frontend/src/hooks/useContractStream.ts`: a delta-first connection
  reconnects after 250ms·2^(n-1), capped at 30s, and ignores frames while
  waiting. After 5 consecutive tries it logs `contract-stream.unseeded`
  (wsLog + console.warn) once per streak. A snapshot, or a connection
  opened another way, resets or supersedes the backoff.

## Tests

- `manager_test.go`: late joiner gets snapshot first (and no in-flight
  delta); 20 concurrent late joiners get one re-snapshot (2 connections
  total); first subscriber's stream stays ordered across the re-snapshot
  (`snap@10 ev11 ev12 snap@12 ev13`, no Resync); `fanout` unit test for
  withholding and coalescing. The three manager tests fail on the old
  manager. `-race -count=20` green.
- `useContractStream.test.tsx`: exact backoff schedule, single
  `contract-stream.unseeded` diagnostic, cap; a snapshot resets the backoff.

## #2325

#2325 (dead session view on click-away/click-back, closed) relied on the
fold being "re-delivered snapshot-first to every returning viewer". That was
only true when the returning view was the sole subscriber. Its fix (the fold
busy leg plus the lease re-latch) stands. This change makes that fold leg
work when another tab or device holds the upstream.
