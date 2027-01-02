# Worklog: a deleted pi session answers GetSnapshot not_found, never IDLE

**Date:** 2027-01-02 (cluster-side thread 149, 2027-01-02 00:24 PT)
**Session:** Worker for `tsk-remote-marigold-triumphs`. Worktree `/workspace/wt-pi-snapshot-notfound`, branch `fix/pi-snapshot-not-found`, from origin/main `cd0cdf918`. PR #2853.
**Status:** Implemented and tested locally; PR open for review.

---

## Objective

On 9e2704ef, GetSnapshot for a deleted pi session (552bfbd6…) answered IDLE instead of not_found. Presence, the drain, the ghost cleanup and the UI then treated the deleted session as alive and idle. A deleted or never-created pi session must get the definitive not_found (the contract opencode answers, #2703), never a default IDLE.

## Root cause

1. **The authority kept the record.** `sessionstate.Authority` has no session-deleted event. A successful `DeleteSession` Act left the record in `a.sessions` with its last status, so `GetSnapshot` answered IDLE, presence kept the row, and the subscribe-time snapshot still listed it. Only a later reseed could drop it.
2. **The bridge spawned a child for any id.** `POST /v1/pi/sessions/<id>/rpc` attaches, and attach spawns `pi --mode rpc` for whatever id it is given. A child started for a deleted or unknown id answers `get_state` as an empty idle session, so the API-side `GetSession` probe (`probeSessionAliveByID`: reconcile reap, orphan purge, adopter) read "live". The pi aggregator's `Forget` also had no callers, so statusz kept listing deleted sessions as idle.

## Decisions

1. **Drop on a harness-confirmed delete only.** Success, or the harness's connect `not_found`, drops the record and the session's asks (answered ones too, since a deleted session cannot resume), queues the one-shot presence dead row (only when a presence sink is wired, so the queue cannot grow unread), and tombstones the id. An indeterminate failure (5xx, harness down) changes nothing.
2. **Tombstone at the fold chokepoint.** `applyLocked` drops events for a tombstoned id before the seq is assigned (counted in `DroppedEvents`). `RegisterDeliverySession` and the `Reseed` seeds skip tombstoned ids. Session ids are never reused, so a bounded map (4096, oldest evicted) is enough.
3. **Bridge verdict.** A deleted id (aggregator tombstone) with no persisted file → 404 `session not found` for every command and for the attaching events subscribe. A read command (`get_state`, `get_session_stats`, `get_entries`) for an id with no file and no aggregator cell → the same 404. Write commands for an unknown id still attach, so a session created before a bridge restart that never flushed its file can still take its first turn. A session-dir read failure is not a verdict; the command goes through.
4. **Phrasing.** `session not found: <id>` with a 404 is already typed `errPiSessionGone` → `agent.ErrSessionNotFound` by the pi transport. No API-side change was needed: `probeSessionAliveByID` callers and `HardDeleteSession` (#2751) already treat it as definitive.
5. **Explicit create lifts the tombstone** (`handleSessionCreate` → `Revive`).

## Validation

- `sessionstate/deleted_session_test.go`:
  - delete → not_found, while an existing idle session stays IDLE;
  - a late event, delivery registration or reseed does not resurrect the session;
  - an id never seen is not_found;
  - a harness not-found delete drops the record, and a failed delete keeps it;
  - presence publishes dead exactly once and drops the row.
- `pi_bridge_notfound_test.go`:
  - the real bridge handler answers 404 after a delete, and for a never-created read, with no child spawned;
  - statusz drops the row, and a late fold does not revive the cell;
  - re-create works, and a persisted idle session still answers;
  - `pi.Adapter.GetSession` over the real loopback wire is `ErrSessionNotFound` for deleted and unknown ids and found for a live idle one.
- Born-red: with the non-test changes stashed, 4 of 6 bridge tests and 3 of 5 authority tests fail (the remaining ones pin unchanged behaviour: unknown id, failed delete, re-create, persisted idle). The reviewer reproduced this independently on the merge-base.
- `go test ./cmd/workspace-agentd/sessionstate/ ./pkg/agent/pi/` green; golangci-lint 0 issues. `TestPiRefreshEnv_AppliesDeltaToChildEnv` and `TestSupervisePiSubprocess_GracefulShutdown` fail locally on main as well (environment).

## Formal layer

Not modeled; the scope note is in `spec/tla/README.md` under `SessionIndexReconcile.tla` ("the agentd-plane delete tombstone"). The probe fix makes production match the model's existing premise. The authority tombstone is the agentd-plane twin of `DeleteTombstones`.

## Review round 1 (PR #2853)

- test-integrity (rule 14): added the TLA scope note (README and PR body).
- style (rule 9): added this worklog.

## Limits carried forward

- The tombstones are in memory. After an agentd or bridge restart, a deleted id falls under the never-seen rule: reads are still not_found and the authority never reseeds it (no file), but a write command for it would attach a fresh child.
