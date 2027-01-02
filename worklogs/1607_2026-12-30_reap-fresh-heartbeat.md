# Worklog: a fresh heartbeat is live-process evidence; a reaped worker gets a typed claim_reaped answer

**Date:** 2026-12-30
**Session:** Board task `tsk-solvent-sunrise-verifies`.
**Status:** Complete

---

## Objective

The 2026-12-30 12:51 PT workspace restart (tsk-mild-rift-hauls): the worker answered its lease nudge at 12:54:24 (heartbeat 200, `extended:true`, lease → 13:04), and at 12:54:31 the stale-lease chain reconcile reaped the claim for "no live-process evidence". The worker's move to in_review then got 409 "backlog→in_review is not enumerated", and the story was re-dispatched as duplicate work although PR #58 was CI-green. The restart's boot presence republish had marked the interrupted turn idle, so presence and the live set showed nothing, and the heartbeat had cleared the nudge sentinel the arm skips on.

## Work Completed

- `pkg/board/resume_reconcile.go`: the scan skips a claim whose `last_heartbeat_at` is inside the arm's own window (the grace). The guarded write re-checks, under the row lock its UPDATE takes, the token and the lease the scan read (`v.episode`), `nudge_id IS NULL`, and that no heartbeat landed inside the window. A heartbeat between the scan / live-set consult and the write refuses the reap.
- The reap's reclaim event carries `claim_token_sha256` (the reaped token's SHA-256; the token itself is never written).
- `pkg/board/claim_reaped.go` (new): `claimReapedGuard` looks the caller's token fingerprint up in the task's reclaim events. `moveStageTx` (under the row lock) and `Heartbeat` return 409 `claim_reaped` when a write's token was reaped: when, the reason, and "the story was re-queued: stop working it … the next claim will pick it up".
- Wiring of the new code: `GuardClaimReaped` in `board.go`, the frontend golden `boardErrorCodes.json` + hint, the Go parity map, the MCP tool descriptions for `board_heartbeat` / `board_move_stage`.
- `spec/tla/StaleLeaseReap.tla` (new) + `MC_StaleLeaseReap.cfg` (311 distinct) + `NEG_ReapAfterHeartbeat.cfg` (`RecheckUnderLock = FALSE` → `NoReapOfFreshHeartbeat`). SprintBoard does not model this race (its reaper reads the `sessGone` oracle atomically and its `Heartbeat` requires `~sessGone`), so the race got its own small module.

## Key Decisions

- The heartbeat window is the arm's own grace (default 5m). It is bounded: once a heartbeat ages past it, a session still showing no evidence converges as before (pinned).
- The typed answer keys on a reaped-token record, not on the row's current shape, so an unrelated wrong token keeps the `claim_token` / `stage_transition` classes. Only the chain reconcile stamps the fingerprint today; another arm joins by adding the payload key.
- The typed answer is not TLA-modeled (no interleaving to explore); the PG pin covers it.

## Tests Run

- PG integration (`pkg/board`, local PG 16 with `api/migrations`): `TestPin_ReapFreshHeartbeat_ScanSide`, `TestPin_ReapFreshHeartbeat_RowLockRace`, `TestPin_ClaimReaped_TypedAnswer` red before the fix (reaped / `claim_token`), green after, in `TestBoardSuite` and `TestBoardSuiteConstrainedPool`. Full `go test -race -tags integration ./pkg/board/...`: ok.
- `spec/tla/run-tlc-lane.sh`: LANE PASS (`NEG_ReapAfterHeartbeat` fails as pinned). `go test ./spec/tla/`: ok.
- `go test ./pkg/board/`, the handlers parity test, the agentd MCP/board tests, `golangci-lint` on `pkg/board` (with and without `integration`): clean.

## Files Modified

- `pkg/board/resume_reconcile.go`, `pkg/board/stage.go`, `pkg/board/board.go`, `pkg/board/claim_reaped.go` (new)
- `pkg/board/reap_fresh_heartbeat_integration_test.go` (new), `pkg/board/resume_reconcile_integration_test.go`
- `api/internal/handlers/board_guard_codes_parity_test.go`, `frontend/src/api/boardErrorCodes.json`, `frontend/src/lib/boardRules.ts`, `cmd/workspace-agentd/mcp_server.go`
- `spec/tla/StaleLeaseReap.tla`, `MC_StaleLeaseReap.cfg`, `NEG_ReapAfterHeartbeat.cfg` (new), `models.tsv`, `negatives.tsv`, `README.md`
- `.github/workflows/ci.yml` (the new pins join the BoardSuite pins leg), `CHANGELOG.md`, this worklog
