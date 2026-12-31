# Worklog: pi abort re-queue never loses a queued message

**Date:** 2026-12-30
**Session:** tsk-level-seasoning-seizes — an owner message ("status") queued during a long pi turn was lost around an abort
**Status:** Complete

---

## Objective

Find where the queued "status" message went (workspace 9e2704ef, pi session 4301f5d5…, outbox
`ob_1798658859842513560_a192f353…`), and make sure no queued message is ever dropped: a message
leaves the outbox only once pi has durably accepted it; the abort's drain plus re-queue keeps every
message, in order, exactly once; the design 0082 MF-F pause-mode abort never loses one.

---

## Work Completed

### Root cause (code evidence; pi 1.10.0 source read from the pinned release tarball)

- **The outbox completes on the agentd ledger's `admitted`** (`api/internal/handlers/outbox_terminus.go`
  `completionFor`). For pi, `piAdmitter.Admit` admitted as soon as `adapter.Send` returned.
- **`Send` returned success while pi had only queued the message.** A prompt sent during a run gets
  the `queued` disposition and lives in the child's memory until pi delivers it
  (`AgentSession._queuePrompt`). `Send` then waits for `agent_settled`. An abort's settle
  (`aborted: true`) ends that wait with the message still queued, and `Send` returned the newest
  transcript entry as if delivered. The unconditional interrupt does not take the admission lock by
  design (`sessionstate/actions.go`), so the abort races the in-flight admission.
- **The bridge's dedupe answer was also treated as delivered.** A re-drive of a key already forwarded
  gets the synthetic `handled` (`pi_bridge_dedupe.go`), and the admitter admitted on it. If pi had
  *refused* the first forward (`success:false`, e.g. "Cannot submit a prompt while compaction is in
  progress"), the key was kept anyway, so the message was acked and never reached pi.
- **The drain could miss a racing message and the re-queue could drop drained ones.** `Abort` drained
  once, before the abort, so a message arriving during the abort was not restored with the others.
  The re-queue ran on the caller's context (an abort that used it up failed every `follow_up`), re-used
  the possibly dead child's client, and only logged failures.
- **After the abort, pi's memory was the only copy.** pi 1.10 does not run queued messages after an
  aborted run (`_startRun`: `while (!this._agentRunAbortRequested)`); the idle child holds them until
  the next wake. The idle reap (15 min) and the fleet cap released such a child, dropping the queue.

Path consistent with the incident: the 12:17:30 drain returned only "Continue" (queued since 09:33, so
the same child and an intact queue). Nothing in pi 1.10 removes a queued text except delivery or a
new process, so "status" was not in pi's queue at that drain: its prompt reached pi during the abort.
The abort's settle ended its admission's `Send` wait, the row was admitted and the outbox removed it,
and the copy left in the idle child's memory was then lost with the child. The cluster logs were not
readable from this workspace; the confirming lines are agentd's `pi abort` / `sessionstate` admission
lines and the outbox completion timestamp for that entry.

### Fix

1. **Admit only on the persisted user entry** (`cmd/workspace-agentd/sessionstate_pi_wiring.go`). New
   `pi.Adapter.SendForDelivery` reports the disposition. On `queued` or `deduped` the admitter checks
   the transcript for the user entry; without it, it returns `sessionstate.ErrAdmissionHeld`.
2. **Held rows** (`sessionstate/ledger.go`). `driveAdmission` treats `ErrAdmissionHeld` as not an
   attempt: it re-drives with a 2 s → 60 s backoff (bounded at 24 h) and the row stays LEDGERED, so the
   outbox keeps its entry. The reconcile sweep's 1-minute admission deadline skips held rows.
3. **Abort** (`pkg/agent/pi/adapter.go`): clear_queue → abort → clear_queue; `Requeue` restores on a
   detached 30 s budget, retries each message against a freshly attached child, and returns
   `*RequeueError{Pending}`. New `AbortHold` (pause mode) returns the drained messages without
   re-queueing them.
4. **Bridge** (`pi_bridge.go`, `pi_bridge_dedupe.go`): un-admit the key on a `success:false` response;
   remember which keys a clear_queue drained and re-admit them in the generation that takes the
   keyless re-queue (no duplicate after a restart between drain and re-queue).
5. **Reap / fleet cap** (`pi_state.go`, `pi_reap.go`, `pi_policy.go`): a child whose queue is not empty
   (`queue_update`, `pendingMessageCount`) is never released.
6. **Design 0082 §4.7**: the pause-mode abort never drops a held message (replaces "dropped with an
   audit event").

### Review round 1 (bounce)

- `TestPiLedgerBootReplayRestoresInFlight` failed: the boot replay's re-drive got the bridge's
  deduped answer for a key whose first forward had STARTED a run, and the held path waited for a
  transcript entry the fixture stamps outside the window. Fixed in the admission path: the bridge
  records pi's disposition per key and the no-op answer carries it (`forwarded`). A deduped repeat of
  a `started` forward is durable (pi persisted the entry at the run start) and admits; a `queued` or
  unknown one stays held. A re-queued key reads `queued` again.
- `SessionPropagation.tla` scope note (model header and `spec/tla/README.md`): the model's queued row
  is now LEDGERED-held; the abort/drain/re-queue, outbox ack, held-row re-drive and reap guard are out
  of the model and pinned by tests. No invariant changes.
- Worklog back on the `NNNN_` sentinel.

### Review round 2 (bounce)

- Data race: held drivers outlived their test and read the package-level held tunables other tests
  wrote. The driver now snapshots `HeldRetryBackoff` / `HeldRetryMaxBackoff` / `HeldMaxAge` at
  construction, and `Authority.Close` stops every held re-drive (the row stays LEDGERED for the next
  boot's replay). Pinned by `TestDriveAdmission_CloseStopsHeldDriver`.
- Order pins were scheduling-dependent (each Deliver admits on its own goroutine): the abort pins and
  the queued-window order pin now wait for each prompt to reach pi's queue before sending the next.
- Hardened two pins that also flake on main under local `-race -count=5`: the class pin's
  mid-delivery-restart case re-arms like the outbox if the respawn outlasts the ladder, and
  `TestPiBridgeDedupe_ResponseLostKeepsKey` waits for the child to log the written prompt.
- `go test -race -count=5` over the abort, queued-window, duplicate-delivery, boot-replay, bridge and
  reap pins: green.

- Main gained #2730's pause-mode abort (`agent.WithPauseAbort` on `Abort`: drained input dropped).
  Merged in: `Abort` with the pause mark drains (both drains) and does not re-queue, and an owner
  message is not lost: its ledger row stays held, and the bridge releases a drained key nobody
  re-queued within 30 s (`bridgeDrainedRestoreGrace`) to the held re-drive, which re-prompts it; a
  late keyless re-queue of that message is swallowed (exactly once). This also recovers a failed
  ordinary restore. Pins: `TestPiPauseModeAbort_OwnerMessageIsRedelivered`,
  `TestPiBridgeDedupe_UnrestoredDrainIsRepromptedOnce`. Design 0082 §4.7 updated.

---

## Key Decisions

- Durable acceptance for pi = the user entry in the transcript. pi has no durable queue, so holding
  the ledger row until then makes the outbox the backstop.
- A re-queue retry after a lost `follow_up` response may queue a message twice. Chosen over loss.
- The 2026-12-13 duplicate-delivery pins asserted ADMITTED during the queued window (the lossy ack).
  They (and the queued-window suite) now assert HELD during the window and ADMITTED after it,
  with the same one-prompt bound.
- Residual (recorded in 0082 §4.7): a child replaced while a pause holds an outbox message delivers
  it during the pause and again at RESUME — a duplicate, never a loss.

---

## Blockers

None.

---

## Tests Run

- `go test ./pkg/agent/pi/` — new `abort_requeue_test.go` (pi 1.10 queue model): many queued then
  abort, abort racing a send, child restart between drain and re-queue, caller deadline spent by the
  abort, re-queue failure surfaced, `AbortHold` hold/restore, disposition reporting.
- `go test ./cmd/workspace-agentd/sessionstate/` — new `held_admission_test.go`.
- `go test ./cmd/workspace-agentd/` — new `pi_abort_requeue_test.go` (real fake-pi subprocess through
  the bridge and the ledger), `pi_queue_hold_test.go`; updated `user_message_dup_delivery_test.go`.
- Mutation checks: reverting the admitter's held check reddens all agentd abort pins and the
  duplicate-delivery pins (`admitted while the message sits only in pi's in-memory queue`), and
  `TestPiQueuedMessage_ChildReleasedWhileQueued_IsRedelivered` loses the message. Reverting the second
  drain / detached re-queue / re-attach reddens the adapter pins. Reverting the bridge and reap
  changes reddens their pins.
- `golangci-lint run ./pkg/agent/pi/... ./cmd/workspace-agentd/...` — 0 issues.

---

## Next Steps

- 0082 S2b (pause-mode abort wiring) calls `AbortHold` and must `Requeue` the held messages with
  RESUME (or at once if it cannot hold them).

---

## Files Modified

- `pkg/agent/pi/adapter.go`, `pkg/agent/pi/transport.go`
- `pkg/agent/pi/abort_requeue_test.go` (new), `fixture_test.go`, `driftgate_test.go`,
  `testdata/commands_golden.jsonl`
- `cmd/workspace-agentd/sessionstate/ledger.go`, `sessionstate/held_admission_test.go` (new),
  `sessionstate/provider429_admission_budget_test.go`
- `cmd/workspace-agentd/sessionstate_pi_wiring.go`, `pi_bridge.go`, `pi_bridge_dedupe.go`,
  `pi_state.go`, `pi_reap.go`, `pi_policy.go`
- `cmd/workspace-agentd/pi_abort_requeue_test.go` (new), `pi_queue_hold_test.go` (new),
  `pi_fake_test.go`, `user_message_dup_delivery_test.go`, `queued_window_suite_test.go`
- `design/0082_2026-12-29_board-admission-hierarchy.md`, `CHANGELOG.md`
