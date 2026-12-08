# pi compact: busy sessions answer "scheduled" — the boundary watcher fires at the turn's end

**Story:** tsk-ivory-patio-waits (the pi S2/S3 integration epic
#2164; the follow-up to PR #2237 — the compact-verb closure's busy
branch). **Branch:** `fix/pi-compact-busy-scheduled` off `origin/main`
(f0275e083). **Isolated worktree:**
`/workspace/2238-pi-compact-scheduled-wt`.

## The finding

PR #2237 wired pi's compact RPC, but its busy branch refused at call
time: `pi: the session is busy — pi's manual compaction never
interrupts a running turn; retry when the current turn ends.` The
refusal was HONEST (pi's `AgentSession.compact` aborts a running turn,
so an immediate detached fire would kill the very turn the
"scheduled" promise claimed to wait for — the claret-persimmon guard
one layer deeper) — but it failed the MOST COMMON caller: a worker
calling `llmsafespaces_compact` on ITSELF mid-turn (context filling
up). The worker IS the busy session; its own compact call always
failed, and "retry when the current turn ends" is advice a worker
inside the turn cannot act on. On opencode the same call answers
`scheduled` — the summarize route queues server-side and completes at
the turn boundary, so the promise keeps itself.

## The fix (the wait is real, so the promise is real)

`cmd/workspace-agentd/compact_pi_boundary.go` (new) — the boundary
watcher, plus the `compactSessionPi` busy-branch rewrite in
`compact.go`:

- **Busy branch:** `compactSessionPi` answers `"scheduled", nil` —
  the mcpCompact envelope renders the exact opencode shape
  (`{"status":"scheduled","detail":"session is busy (likely your
  current turn); compaction runs when the current turn ends"}`); the
  Act arm's frozen empty CompactResult matches the opencode act arm
  byte-for-byte (both discard the status string).
- **The watcher:** one goroutine per queued session polls
  `client.GetSessionStatuses` — the SAME status channel the call-time
  verdict read (the design-0055 busy authority as the sidecar's seam
  wiring injects it; classified by the lane-6
  `sessionStatusSaysBusy` table) — until the target stops saying
  busy. On an observed idle it checks busy again IMMEDIATELY before
  firing, against the FRESH authority (r1: one control-socket read of
  the supervisor's live aggregator — see the r1 section; a new
  prompt between observation and fire re-arms the wait, a failed
  probe holds the fire fail-closed). Only then does it fire the
  compact RPC (`SessionSummarize`, the ONE mechanism) and log the
  outcome — the caller already holds its response.
- **Deletion:** the target's entry vanishing from the status map (the
  map is snapshot-atomic; an entry present at schedule time cannot
  silently disappear from a read) means the busy authority FORGOT the
  session — the watcher logs and exits, never firing.
- **Dedup:** `schedulePiBoundaryCompact`'s registry (package-level,
  keyed by resolved harness id — the queue outlives the per-invocation
  seam client). A second compact while queued answers the same
  `scheduled` and arms nothing; the slot frees on watcher exit, so a
  later compact queues fresh.
- **Timeout:** the wait is bounded at 10 minutes
  (`context.WithTimeout(context.WithoutCancel(ctx), …)` — the opencode
  leg's detached-fire discipline: the arming tool call's cancel never
  takes the wait down). A timed-out queue is a logged WARN, never a
  caller-visible error.
- **The claret-persimmon guard stands:** the capability check at
  `compactSession` entry (an arm with no compaction verb refuses at
  call time, busy or not) is untouched — `TestCompactSession_
  IncapableArm_RefusesEvenWhenBusy` runs unchanged. The pi arm HAS
  the verb, the wait is real, and the fire lands only on a
  re-confirmed idle target — never at a running turn.

The opencode busy path is byte-identical to the pre-fix shape (the
parity pin — the #2145/#2219 suites run unchanged).

## The born-red pins

- `cmd/workspace-agentd/compact_pi_boundary_test.go` (new) — the
  watcher's unit pins, scripted against the waiter's two-func surface
  (status/fire): the busy→idle fire lands exactly once; the re-prompt
  confirm (idle observed, busy on the confirm read → no fire, watch
  resumes → idle confirmed → fires); deletion drops the queue;
  transient read misses keep watching; timeout bounds the wait; the
  schedule registry dedups (second call false, slot frees after the
  fire, a fresh schedule re-arms).
- `cmd/workspace-agentd/compact_pi_e2e_test.go` — the real-chain pins
  on the piSeamFixture bridge + scripted pi fake:
  `TestMCPCompact_PiHarness_BusySchedulesAndFiresAtBoundary` (the
  task's born-red scenario: busy → `scheduled` — including the
  omitted-session_id SELF-compact form resolving the single busy
  session — dedup answers the same shape, NOTHING on the wire while
  busy, the busy truth flips to idle (the turn ends), the compact
  fires exactly once, the registry slot frees) and
  `TestMCPCompact_PiHarness_BusyDeletedDropsQueue` (the deletion edge
  on the real seam binding). The Act route re-pinned:
  `TestPiActorAct_Compact_BusyMatchesOpenCodeRoute` (busy Act answers
  the frozen empty CompactResult — the opencode act arm's shape — and
  the boundary fire lands once after the flip). The idle-compacts and
  model-override-refused pins run unchanged.
- Mutation-verified RED (three mutations, each restored before the
  next): (1) the busy branch reverted to the pre-fix refusal — both
  e2e busy pins fail on the refusal error (`a busy pi target must
  answer scheduled` / the Act error); (2) the dedup guard neutered
  (`false && queued`) — the unit dedup pin fails on the
  second-schedule verdict and the e2e exactly-once pin fails on the
  double fire; (3) the confirm re-read skipped (confirm reuses the
  observed map) — the re-prompt pin fails on its fire-time assertion
  (the fire happened at read 2, the first idle observation, not read
  6 after the busy confirm) and the core pin fails on its read count.

## Gates

`go build ./...`, `go vet ./cmd/workspace-agentd/`, `make fmt-check`,
`golangci-lint run` (v2, touched packages — 0 issues), the compact +
boundary test families green with `-race`, and the full
`./cmd/workspace-agentd/` suite minus a PRE-EXISTING pair:
`TestSupervisePiSubprocess_{GracefulShutdown,RepeatSignalExitsAtOnce}`
fail identically on CLEAN origin/main (verified by `git stash -u` +
re-run in this worktree — 60s ladder timeouts, unrelated to this
change; no compaction code on their path). See the PR for the exact
head's runs.

## r1 — review round 1 remediation (pi-boundary-stale-snapshot-fire)

The AI review's robustness finding, validated and fixed: the pre-fire
confirm re-read rode the SAME ~5s-stale harness-status snapshot as
the observation (both binds of `client.GetSessionStatuses` read the
readiness loop's cached store), so a turn that started between the
snapshot's idle flip and the fire was invisible to BOTH reads — the
watcher would fire pi's compact (which aborts the running turn) at
the just-started turn, once per queued compact, contradicting the
never-at-a-running-turn guarantee. And unlike the call-time idle
path (which fires only when a caller happens to land inside the
window), this fire is automatic.

The fix — the fire gate now reads the FRESH authority:

- `pollOnce`'s confirm step calls `piFreshSessionStatuses` (a
  package var; production default `piControlSocketSessionStatuses` —
  ONE control-socket `harness_status` round trip reading the
  supervisor's LIVE aggregator fold, the design-0055 busy authority,
  5s-bounded per probe) instead of re-reading the snapshot. A busy
  probe re-arms the wait; a FAILED probe holds the fire —
  fail-closed: no fresh evidence, no fire (the queue retries on the
  next tick, bounded by the watch timeout).
- The snapshot channel keeps the cheap per-tick poll and the
  deletion edge; the fresh probe runs only at the fire gate (one
  RTT per idle observation, never per tick).
- Pins (mutation-verified RED — the probe neutered to re-read the
  snapshot):
  `TestPiBoundaryWaiter_FreshProbeVetoesStaleSnapshotIdle` (the
  reviewer's exact scenario — stale observation AND stale confirm
  idle, fresh busy → no fire), `..._FreshProbeFailureHoldsTheFire`
  (probe error → no fire), `..._FreshProbeSessionGone`
  (fresh-absent → the queue drops), and the e2e twin
  `TestMCPCompact_PiHarness_FreshProbeVetoesStaleSnapshotIdle` on
  the real seam chain (the stale map flips idle, the fresh stub
  stays busy → Never fires; the fresh flip lands the fire).
- The unit `RePromptBeforeFire` pin re-scripted for the two channels
  (snapshot busy → snapshot idle + fresh busy → veto → snapshot
  idle + fresh idle → fire; the fire's read-count asserts the fire
  happened only AFTER the busy fresh probe was consumed).
- The fire-expecting e2e pins install a flippable fresh stub
  (`withSeamPiFreshStatuses`): the fixture runs no control socket,
  so the production default would fail-closed and hold the fire
  forever — which IS the safe posture the veto pins exercise.
