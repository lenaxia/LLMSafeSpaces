# Lane 6: ONE busy vocabulary — the raw-status table every agentd surface reads

2026-12-05 · branch `fix/2151-lane6-busy-vocab` · issue #2151 Option 5 lane 6 (phase-1 state audit finding D9) · stacked on `feat/0073-lane1-presence-publisher` (PR #2146 — the presence surface lives there; option-independent, no flag dependency, no lane-merge wait)

## §1 The finding (D9)

Two busy vocabularies disagreed on the same pod. The statusz registry
floor counted `busy`/`retry`/`error`/`compacting` as live
(`registrySaysBusy`, session_tracker.go:912-919), MCP
`session_metadata` counted `busy`/`retry` only (mcp_tools.go:1497),
and the 0073 presence row's pi leg counted `busy` only
(board_presence_publisher.go). A harness session in `error` read BUSY
on the statusz floor and NOT-busy on `session_metadata`: two agentd
surfaces, opposite answers for one session.

The pre-lane repro (the pin authored first, run on the base):

- `error`: floor busy, metadata not-busy, presence idle — three
  surfaces, two answers;
- `compacting`: same split;
- `retry`: floor/metadata busy, presence idle.

## §2 The mapping decision

The #1574 definition discipline (one busy definition, computed once,
served to every view — "two definitions of busy is how the #1573
tracker/projection divergence happened") applied to the raw-status
plane: `session_status_vocab.go` holds ONE table,
`sessionStatusSaysBusy` is its only lookup, and every surface that
classifies a live `/session/status` value reads it.

The ruling (pinned as content, P-D9): a raw status value is live turn
activity — busy — iff the harness has NOT declared the turn ended.
Only `idle` declares a turn ended.

- `busy` — streaming. Live.
- `retry` — backoff INSIDE a running turn (the turn resumes; it did
  not fail). Live.
- `error` — a turn tearing down. The #1722 wire observation: the
  abort's clear burst is `session.error` THEN `session.status idle`,
  ~30ms apart — error is PRE-idle, not post-turn. The tracker's SSE
  marks, the registry floor, and the sessionstate `LiveBusy` seeds all
  already held this answer (three independent sites chose it for
  safety); the MCP and pi-presence legs were the outliers. A registry
  that says `error` has not declared the turn ended — reporting
  not-busy fabricates a turn-end the harness never declared.
- `compacting` — a compaction turn is a turn. Live.
- unknown values — never busy evidence (wire drift is not a turn
  declaration; an UNREADABLE registry never reaches the table — the
  floor's staleness-grace and the seeds' `liveUnknown` handle read
  failure conservatively before this mapping is consulted).

This is the raw-status plane's answer ("has the harness declared the
turn ended?"), deliberately NOT the projection's #1574 derived busy
(streaming ∥ in-flight parts ∥ queue depth, the #1578 errored-session
veto included) — a different input plane that folds event evidence.
The two compose where they meet: the floor respects the #1574
pending-ask carve-out, and the settle clears marks only against
authority idle proof.

## §3 The consumers (all in package main, one table, no import gymnastics)

| Surface | Site |
|---|---|
| statusz registry floor (#1672) | session_tracker.go:848 `applyRegistryFloorLocked` |
| tracker SSE session.status marks | session_tracker.go:599 `handleSessionStatus` |
| sessionstate LiveBusy seeds (#1722 settle gate) | sessionstate_wiring.go:89 |
| MCP `session_metadata` busy | mcp_tools.go:1501 |
| MCP `resolveCallerSession` (delete/bulk self-guard) | mcp_tools.go:1002 |
| MCP compact busy path | mcp_tools.go:1626 |
| MCP `resolveSingleBusySession` (omitted-id default) | mcp_tools.go:1691 |
| MCP send_message delivery label | mcp_tools.go:2025 |
| 0073 presence row, pi leg | board_presence_publisher.go:265 |

`registrySaysBusy` is deleted — its two call sites read the table, and
its doc knowledge (the mirroring claim) became the table's own doc.

## §4 The pin (P-D9, born red, table-driven)

`session_status_vocab_test.go`:

- `TestPin_D9_OneBusyAnswerPerStatusValue` — one row per raw status
  value (`busy`/`retry`/`error`/`compacting`/`idle`/unknown), each row
  driving the three PRODUCTION surfaces (the `cachedState` render
  behind `/v1/statusz`, the real `mcpSessionMetadata` tool against a
  fake harness, and `piPresenceTickOnce`'s published wire row through
  a capturing sink) and asserting ONE answer. No leg reads the table
  directly — a surface that stops consuming it fails the pin even if
  the table stays correct.
- `TestPin_D9_VocabularyTableContent` — the implementation table must
  hold exactly the pinned mapping: no silent row additions, removals,
  or answer flips. The answers ARE the decision.
- `TestPin_D9_MCPBusySitesFollowTheTable` (review round 1) — the four
  NON-metadata MCP busy sites follow the table too:
  `resolveCallerSession`, `resolveSingleBusySession`, `mcpCompact`'s
  busy path, and `send_message`'s delivery label, each driven through
  its real tool path per LIVE row. Revert-window proven: with
  `mcpCompact` temporarily reverted to the busy/retry-only form the
  pin fails its error/compacting rows (the exact D9 shape), green
  again on the table.

Born red on the base (assertion failures, not build failures): the
`error` and `compacting` rows fail floor∥metadata agreement, the
`retry`/`error`/`compacting` rows fail presence agreement — verified
on the lane-1 base commit before the implementation landed.

## §5 The audit — every other raw-status classifier

- `pkg/agent/opencode/adapter.go` `liveTurnStatus` (the orphaned-tool
  repair): keeps its OWN deliberately-divergent answer — `error` is
  turn-ended THERE so an orphaned running part can close (the
  2026-09-11 eternal-spinner incident, worklog
  `0943_2026-09-15_graceful-restart-interrupt.md` — its repair would
  reintroduce itself if error held the part open), and unknown values
  are conservatively live (a wire-drifted value must not manufacture
  false aborts). Its comment claimed to "mirror the tracker's busy
  mapping" — a claim that was already false before this lane (the
  tracker included error). Comment corrected to state the deliberate
  divergence; zero behavior change.
- `api/internal/handlers/agent_drain.go` (`typ != "idle"`): agrees
  with the table on every known value by construction (not-idle ⇔
  live-turn for all five rows); its stricter unknown-value posture
  (a wire-drifted value blocks drain) is the drain gate's own
  conservatism. Untouched.
- `sessionstate_wiring.go`'s list-status seed mapping
  (`busy`/`error`→abi statuses) feeds the fold's #1578 veto input —
  the LIST status plane (idle-biased durable records), not the live
  registry. Untouched.

## §6 Verification

- `make fmt-check` clean; `goimports -l` clean on both touched
  packages; `go build ./...` and `go vet` clean.
- `go test ./cmd/workspace-agentd/`: green except
  `TestSupervisePiSubprocess_GracefulShutdown` /
  `TestSupervisePiSubprocess_RepeatSignalExitsAtOnce` — both fail
  IDENTICALLY on the pristine lane-1 base (verified in a clean
  worktree at 2b8bbe8d8): pre-existing sandbox signal-delivery class,
  not this lane. `go test ./pkg/agent/opencode/`: green.

## §7 Behavior deltas (the honest list)

MCP `session_metadata` now reports busy for `error`/`compacting`
sessions (pre-idle honesty: the harness has not declared the turn
ended); the pi presence row publishes `mid_turn` for
`retry`/`error`/`compacting` (was: idle — a retrying worker published
idle while its turn was live). The statusz floor, tracker marks, and
settle seeds are byte-identical (they already held the table's
answers — that is why the floor's answer won the unification). The
MCP compact/send_message busy paths and the omitted-id resolution now
follow the table: an erroring/compacting target takes the same
detached/after-turn path a busy one does — the conservative direction
each site's guard already preferred.
