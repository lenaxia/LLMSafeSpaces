# Worklog: Recovered asks resolve through agentd

**Date:** 2027-01-01
**Session:** tsk-granite-diagram-loses. An answered question was re-surfaced after every restart, and then reply and reject returned 404
**Status:** Complete

---

## Objective

The owner's "Board cleanup method" question (`frm_2c6051e2c001GNFIMLSBWiwcLi`)
came back 4 times after it was answered. A day later it came back again and
could not be dismissed: every tap returned 404, and worker 274 cleared it by
hand. The goal was to make reply, reject and permission reply resolve
agentd-recovered asks, route those answers to agentd, and give recovered asks
a fixed TTL.

---

## Work Completed

### API routing (`api/internal/handlers/proxy_input.go`, `proxy_inbox.go`)
- `agentdPendingAsk`: a read of agentd's pending set that has no side effects. It takes the
  pod snapshot frame from `Events`, closes the stream, finds the input id in
  `pendingInputs`, and returns the harness session (`internal_session_id`
  when the phrase translator ran). Authority regime only, with a 3s budget.
  A failed read counts as "not held".
- `inputRequestSession`: the harness registry, then the inbox, then
  agentd's pending set. Reply, reject and permission reply therefore reach
  `actAnswerInput` for a recovered ask even when it has no inbox record.
- `tryLateAnswer`: if the harness does not hold the ask but agentd does, it
  falls through to the normal Act path instead of sending the outbox chat
  message.
- `DismissInboxRecord`: when the harness no longer holds the ask, it also
  rejects agentd's copy when agentd still holds it.

### agentd TTL (`cmd/workspace-agentd/sessionstate/asks.go`)
- `recoveredAskTTL = 24h` (fixed, documented, and matching `inbox.TTL`), counted
  from `AskedAt`. `askNow` is the clock seam.
- `recoveryCandidates` retires expired non-live asks at a reseed or restart.
  `reapLostAsks` retires a recovered card already on screen
  (`retireExpiredAskLocked`: INPUT_RESOLVED plus forget). When the reaper finds an
  expired dropped ask, it still stops the stuck turn but does not re-surface the ask.
- A live ask and an answered row whose resume is still owed (A2) never expire.
- New metric outcome `llmsafespaces_durable_asks_total{outcome="expired"}`
  (`Metrics.AsksExpired`).

---

## Key Decisions

- **Route to agentd before the late answer, rather than having the late answer notify
  agentd.** agentd's answer path already does the right thing for a recovered
  ask: one idempotent resume (`msg_answer_<id>`) and then deleting the durable
  row. A "forget" notice from the late-answer path would need a new verb in
  the frozen ABI union. The existing reject verb would start a resume turn
  on a recovered ask, and sending both the outbox message and agentd's resume
  would deliver the answer twice.
- **Look up the ask in the pod snapshot, not with a new Act mode.** The snapshot is a
  read that older agentd builds already serve, so mixed-version pods
  behave the same. An Act-by-id mode would have meant changing the
  limiter's session-required contract.
- **Known remaining window:** an ask agentd holds durably that is not
  projected (the lease diff dropped it, and the reaper has not re-surfaced it
  yet, for about 30s) can still be late-answered through the outbox. The
  TTL bounds that case.

---

## Blockers

None.

---

## Tests Run

- `go test ./api/internal/handlers/ -run TestRecoveredAsk -count=1` passes.
  With the API fix stashed, 5 of the 7 tests fail (the live-path and
  unknown-404 tests pass either way, as they should).
- `go test ./cmd/workspace-agentd/sessionstate/ -count=1` passes, including the
  5 new `asks_ttl_internal_test.go` tests.
- `go test ./api/internal/handlers/ -count=1` passes.
- `go test ./cmd/workspace-agentd/ -skip Pi -count=1` passes. The Pi supervisor
  tests fail on unmodified main in this environment as well.

---

## Next Steps

- After deploy, check `llmsafespaces_durable_asks_total{outcome="expired"}`
  and `answered_after_recovery` on the owner's workspace.

---

## Files Modified

- `api/internal/handlers/proxy_input.go`
- `api/internal/handlers/proxy_inbox.go`
- `api/internal/handlers/proxy_input_recovered_test.go` (new)
- `cmd/workspace-agentd/sessionstate/asks.go`
- `cmd/workspace-agentd/sessionstate/authority.go`
- `cmd/workspace-agentd/sessionstate/asks_ttl_internal_test.go` (new)
- `cmd/workspace-agentd/sessionstate_metrics.go`
- `docs/api/rest.md`
- `spec/tla/README.md`
- `CHANGELOG.md`
