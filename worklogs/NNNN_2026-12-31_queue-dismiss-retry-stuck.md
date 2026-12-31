# Worklog: queue Dismiss and Retry on stuck and "failed" messages (pi and opencode)

Story `tsk-windy-spectacle-speeds` (epic: 0.44.83 release blockers; ships in
0.44.85). Owner report 2026-12-31: "clicking dismiss or retry on a failed
queued message also doesn't clear it in pi", in the #2761 wedge session
(queued entries `pending`, `blockedByInFlight: true`, `lastError: transient
delivery failure: context deadline exceeded`).

## Repro (main before the fix)

API layer, miniredis outbox, message A staged with its delivery stuck, B
pending in the outbox:

| Action | Answer |
| --- | --- |
| `GET queue` | B `pending` + `blockedByInFlight`, A `delivering` |
| `DELETE B` | 503 `session busy delivering; retry shortly` after a 2 s lock wait |
| `DELETE A` | 503; nothing on the pod is touched |
| `POST B/retry` (lock held) | 503 |
| `POST B/retry` (lock free, B pending with lastError) | 404 `error entry not found (retry targets error entries only)` |

agentd/pi layer (fake pi child in a long turn, messages held in pi's
queue): there was no way to withdraw a message from pi's queue or from the
agentd ledger; after the turn boundary every queued message ran.

The UI turned these into "failed" pills: a dismiss 503 or a retry 503 called
`markError`, and pending pills offered no Dismiss at all.

## What changed

- **Outbox** (`api/internal/services/outbox`): `DismissEntry` writes a
  dismissed mark (`outboxdismissed:<ws>:<ses>`, 24 h TTL) before anything
  else, then removes the entry under the existing 2 s bounded lock wait.
  Every lock holder (delivery pass, parked sweep, Recover, Retry) purges
  marked entries first; a delivery that fails for a marked entry drops its
  staged copy instead of restoring it; List hides marked entries. The report
  says whether the agent may hold a copy (staged, a lock holder, or an
  earlier attempt). `RetryEntry` re-arms pending entries as well as error
  ones; behind a held lock it records a retry mark applied by the next lock
  holder (`RetryQueued`), or reports `RetryBlocked` past `StuckAfter`
  (2 min), or `RetryInFlight` for the staged entry.
- **ABI**: additive `DismissDeliveryAction` / `DismissDeliveryResult` /
  `DismissOutcome` and `ACTION_TYPE_DISMISS_DELIVERY` (the freeze gate is
  additive-only; `buf breaking` passes).
- **agentd** (`sessionstate/dismiss.go`): the authority writes a dismissal
  sentinel row (attempt 0, failed, "dismissed by the user") so a later
  Deliver of the entry is born failed and no driver admits it; cancels the
  entry's running admission and waits for it (bounded); takes the session
  lock for a bounded wait so no other admission forwards while pi's queue is
  rewritten; asks the actor's optional `QueuedMessageRemover` to remove the
  message from the harness queue; then fails the ledgered rows (or admits
  them if the harness had already persisted the message). Without a remover
  (opencode) the store's keyed message presence decides "already delivered".
- **pi**: `Adapter.RemoveQueued` is `clear_queue` + re-queue of the other
  messages in order (the bridge re-keys them exactly as for an abort's
  drain, #2745). `piActor.RemoveQueued` matches the row text verbatim or with
  the disk notice `withDiskNotice` may have prepended, and checks the
  transcript when the message is no longer queued.
- **API handlers** (`proxy_queue_actions.go`): Dismiss → 204 / 404 / 409
  `already_delivered` / 502 `agent_unconfirmed` (`action: stop`) / 202 for an
  older agentd. A repeated Dismiss of an entry the outbox no longer knows
  re-runs the pod leg. Retry → 204 / 202 queued / 409 `delivering` / 409
  `session_stuck` (Stop first; tsk-ember-pelican-supports owns Stop's
  escalation) / 404.
- **Frontend**: `queueDisplayState` (failed / waiting / retrying / queued)
  drives the label and the actions; a `notice` replaces the old
  error-marking for unknown outcomes and keeps the pill through refreshes;
  a Stop session button appears with a stuck-session notice.

## Decisions

- **The mark is written before the lock wait, not after it.** A dismissal
  that waited for the lock first is the 503 this story removes; writing the
  mark first makes "no further delivery" true from the dismissal's own
  response.
- **The pi removal is clear_queue + re-queue**, because pi has no
  remove-by-id. Steering messages come back as follow-ups (the same trade
  the abort path makes). Two queued messages with identical text cannot be
  told apart by pi's queue; the first is removed.
- **A harness that does not answer** leaves the sentinel and fails the rows
  (agentd will never re-send), and the API says so (502) with a Stop hint:
  a copy may still sit in a wedged child's memory, and only a Stop clears it.
- **Retry resets attempts** for pending entries the same way it always did
  for error entries; the ledger's (entry, attempt) dedupe and the
  cross-attempt admitted check keep that from creating a second turn.

## Tests

- `api/internal/services/outbox/dismiss_retry_test.go`, the amended
  contention pins in `parked_sweeper_test.go`.
- `api/internal/handlers/queue_dismiss_retry_test.go` (records the repro
  above in its header), the amended `TestOutbox_DismissEndpoint_*`.
- `cmd/workspace-agentd/sessionstate/dismiss_test.go` (stuck admission of
  the entry and of another entry, opencode store presence, harness
  unreachable, capability gating).
- `cmd/workspace-agentd/pi_queue_dismiss_test.go` (fake pi child in a long
  turn, three messages in pi's queue; the dismissed one never runs, the
  others run in order once each; a later Deliver is refused).
- `QueueSection.test.tsx`, `useMessageQueue.test.ts` (state rendering and
  per-state actions, notices, 409/502 handling).
