# Worklog: a paused story's lease lapse is a no-strike release that keeps its implementer; forgiveStrike

**Date:** 2027-01-01
**Session:** Board task `tsk-fuzzy-rodeo-pricks`.
**Status:** Complete (PR #2792)

---

## Objective

The orchestrator paused `tsk-basic-okra-rockets` at 00:12:57 PT before a planned workspace restart. Its lease lapsed while paused, and the ladder's `paused_lapse` reclaim at 00:15:39 ran the ordinary #1813 lapse write: failure_count 0→1, a cooldown, `implementer_session` cleared, the worker deposed and session `ses_d30cd7f7…` archived. Parking a story must cost it neither a strike nor its session, and a manager needs a way to forgive a strike recorded by mistake.

## Work Completed

- `pkg/board/paused_lapse.go` (new):
  - `applyPausedLapseTx` is the ladder's write for a paused victim. It moves the row to backlog with `requeued_at` set and `implementer_session` set to the lapsed assignee.
  - It leaves failure_count, `last_attempt_failed`, `last_failure_at` and the cooldown alone, and does no depose, abort or archive. The reclaim event records `strike:false` and the implementer.
  - Helpers: `pausedEffectiveByIDTx`, `pausedFailureEpisodeCooldownSQL`, `pausedReclaimReason`, `countNoStrikeRelease`, `deposeUnlessPausedTx`, `requeuedByPausedLapse` and the resume re-dispatch text.
  - `forgiveStrike` and the counters `board_paused_lapse_releases_total` and `board_strikes_forgiven_total`.
- `reconciler.go`: the ladder sends `paused_lapse` victims to the new write. In the persona lapse, a paused reviewer gets no strike, no backoff and no depose.
- `phantom_reap.go`, `resume_reconcile.go`, `depose.go`: paused is folded into the no-strike flag and into the cooldown CASE.
- `engine.go`, `requeue.go`, `stage.go`, `rows.go`: the affinity claim of a row re-queued by a paused lapse gets the `BOARD RESUME RE-DISPATCH` turn, not the bounce's failed-review text (`redispatchTo` is shared).
- `service.go` (`TaskInput.ForgiveStrike`, must ride alone) and its wiring:
  - the REST and manager DTOs;
  - `pkg/mcp.BoardStoryBody`;
  - the OpenAPI `BoardTaskUpdateRequest`;
  - the agentd inline spec, the worker pin and the tool schema and description.
- `spec/tla/FailureAccounting.tla`: adds `paused`, `archived`, `Pause`, `Resume`, `Forgive` and `PausedExempt`, with `PausedNeverStrikes` and `PausedNeverArchives`. Born-red configs: `NEG_PausedLapseStrike` and `NEG_PausedLapseArchives`. The count is now 43,172 distinct states.
- Docs: the pause, resume and update tool descriptions, `docs/api/mcp.md`, the orchestrator role prompt, the `pause.go` header and CHANGELOG. The CI Board-suite leg now runs `TestPausedLapse_`, `TestForgiveStrike_` and `TestPin_2100R3_`.

## Key Decisions

- The lease keeps lapsing and is not suspended. This is the smaller change: no new renewal source, #2100-R3's rule that no ladder arm touches a paused row stays intact, and a parked claim does not hold a worker slot.
- "Resume keeps the implementer" reuses the requeue affinity (`requeued_at` + `implementer_session`) instead of adding a new column. The requeue is also attempts-neutral, so the pause-interrupted attempt is not charged twice.
- The phantom and stale-lease arms keep their own reclaim reasons and add `paused:true`. Their reason says why the claim went away; the pause is why it is not a strike.
- `forgiveStrike` is an inline control-plane field on `board_update_story`, like `setCriteriaMet`, and is not a new tool. The external MCP `board_update_item` tool is not wired, to keep this minimal.
- The TLA leg went into FailureAccounting and not SprintBoard: SprintBoard does not model pause, while FailureAccounting owns the strike exemptions.

## Review round 1 (story bounce)

- **Major:** on the restart path, the chain reconcile cleared `assignee_session` on a paused in_progress row and kept the stage. The follow-up RC1 paused release then found both identity columns NULL, so the resume spawned a fresh worker even though the session still resolved. `pausedKeepImplementerSQL` now carries the assignee into `implementer_session` on the phantom reap and the chain reconcile for a paused implementer claim (never a reviewer claim). `TestPausedLapse_ChainReconcileNoStrikeNoCooldown` now resumes and asserts the same implementer is re-dispatched with no fresh spawn. It is born-red: with the carry disabled it fails on the `implementer_session` assertion.
- **Minor:** a manual depose on a paused row costs no strike but still clears the implementer and archives its session, because it is the manager's explicit "this claim is dead". This is now stated in the code, the tool description, `docs/api/mcp.md` and the CHANGELOG.

## Review round 2 (PR)

- `TestPausedLapse_PhantomReapNoStrikeNoCooldown` now pins the phantom arm's implementer carry. After the follow-up RC1 sweep it asserts `implementer_session` is the original assignee. It then re-registers the session, resumes, and asserts the same-implementer re-dispatch with no fresh spawn. Born-red: with only the phantom carry removed, it fails on `implementer_session`.
- The Help text of `board_paused_lapse_releases_total` now says it counts paused no-strike releases from any reclaim arm.

## Assumptions validated

- `tsk-savvy-leopard-supports` is a different cause. Its `last_failure_at` is 2027-01-01T01:15:30Z, seven hours before the restart park (`parked-for-restart.json`, 08:13Z).
- The okra strike came from the ladder's write (reason `paused_lapse`). That is the only arm emitting that reason.

## Tests Run

- PG integration (local PG 16 + `api/migrations`): the full `go test -tags integration ./pkg/board/` passes. The new pins are:
  - `TestPausedLapse_NoStrikeNoArchive_ResumeKeepsImplementer`, `TestPausedLapse_EffectivePauseScopeNoStrike` and `TestPausedLapse_PersonaLapseNoStrike`;
  - the `PhantomReap`, `ChainReconcile` and `Depose` no-strike, no-cooldown pins;
  - `TestForgiveStrike_ManagerForgivesOneAudited` and `TestForgiveStrike_Refusals`.
- Born-red: disabling the ladder branch fails the headline pin with 0→1, and dropping paused from the phantom and chain cooldowns fails their pins.
- TLC with the lane's flags: MC passes (43,172 distinct, 138 pruned); each NEG fails on exactly its property. `go test ./spec/tla/` passes.
- The agentd forgive, parity and file-param tests pass, as do the handlers parity and the server OpenAPI contract. golangci-lint is clean.

## Files Modified

- `pkg/board/{paused_lapse.go (new), reconciler.go, phantom_reap.go, resume_reconcile.go, depose.go, engine.go, requeue.go, stage.go, rows.go, service.go, pause.go, orchestrator_role_prompt.md}`
- `pkg/board/{paused_lapse_integration_test.go (new), ladder_paused_renewal_audit_2100_integration_test.go}`
- `api/internal/handlers/{board.go, board_automation_manager.go, board_parity_test.go}`, `pkg/mcp/client.go`, `sdks/openapi.yaml`
- `cmd/workspace-agentd/{board_manager_tools.go, mcp_server.go, board_validate_file_test.go, board_forgive_strike_test.go (new)}`
- `spec/tla/{FailureAccounting.tla, MC_FailureAccounting.cfg, NEG_AnsweredStrike.cfg, NEG_PausedLapseStrike.cfg (new), NEG_PausedLapseArchives.cfg (new), models.tsv, negatives.tsv, README.md}`
- `.github/workflows/ci.yml`, `docs/api/mcp.md`, `CHANGELOG.md`, this worklog
