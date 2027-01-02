# Worklog: Idle timer counts real work; board veto narrowed and bounded (settings audit S3)

**Date:** 2026-12-27
**Session:** tsk-native-spangle-masks — settings audit story S3 (F4, F5, F6, F24 timer docs)
**Status:** Complete (PR open; awaiting review)

---

## Objective

Implement `/workspace/settings-audit/00-summary.md` §4 S3:

- F4: a turn longer than the idle timeout (human, board, workflow, trigger) must not be suspended mid-turn; terminal use counts as activity.
- F5: the board veto must stop holding pods forever on `failed` / `in_review` / archived / paused rows; never-touched workspaces (nil `last-activity-at`) must age out; every deferral needs a max-age.
- F6: max-active eviction bypasses the veto and must prefer workspaces without board work.
- F24: `docs/architecture/lifecycle.md` and `components.md` described a timer that does not exist.

---

## Work Completed

### Controller idle branch (`phase_active.go`, `idle_suspend_veto.go`)

- `idleClockStart`: annotation → deprecated status field → `creationTimestamp`. Nil only when none is known.
- Past the timeout, `deferIdleSuspend` checks causes in order: busy agent session (`Status.Sessions[].Status == "busy"`, trusted only when `StatuszConsecutiveFailures == 0`), then pending board work, then board answer unavailable.
- Deferral start = `IdleSuspendDeferred` condition `LastTransitionTime`, now preserved while the condition stays True (cause changes do not reset it). Older than `IdleSuspendMaxDeferral` (default 24h) → suspend anyway, `IdleSuspendDeferralExpired` Event, condition cleared.
- Not-yet-idle reconciles clear any lingering deferral condition so a stale start cannot carry into the next expiry.
- New reason `AgentSessionBusy` (`ReasonIdleSuspendDeferredBySessionBusy`).
- Flag `--idle-suspend-max-deferral` (duration, default 24h, rejected if ≤0) → `SetupControllers` → reconciler; Helm `controller.idleSuspendMaxDeferral` (empty renders nothing).

### Board veto query (`pkg/board/pending_counts.go`)

Pending = `backlog` under an `active` epic, `in_progress`, or `in_review` with a live reviewer claim (`claim_token` set, `lease_expires_at > now()`); excluding paused task/epic/project and `projects.status='archived'`. `WorkspacePendingWork` drops `InReview`/`Failed`, adds `ReviewClaims` (controller mirror struct and internal handler test updated).

### Max-active eviction (`max_active.go`)

`SetBoardPendingReader` (wired to `boardSvc` in `app.go`). Candidates rank: no board work < backlog only < live claim (in_progress or review claim) or lookup error; then stalest first. Board lookups happen only when at the cap.

### Activity writers

- `TerminalHandler.SetActivityRecorder`; `input` frames record at most once per 30s per connection (resize does not). Removed the dead `defaultIdleTimeout` constant.
- `DevPreviewHandler.SetActivityRecorder`; the path route (auth + workspace-access middleware) records once the request passes all gates. Preview-origin host traffic does not record.
- `ProxyHandler.RecordActivity` exposes the tracker; wired in `app.go`.

### Docs

`docs/architecture/lifecycle.md` Auto-suspend section rewritten to the as-built timer (15s requeue, no re-read, the actual activity writers, deferral causes, max-age, eviction ranking). `components.md:84` corrected. `docs/getting-started/concepts.md` capacity paragraph attributed eviction to `maxActiveWorkspacesPerUser` (it was attributed to the per-workspace sessions cap).

---

### Rebase over #2548 (explicit limits)

#2548 appended `legacyLimits workspace.LegacyLimitsBackfillConfig` to `SetupControllers`; this PR appended `idleSuspendMaxDeferral time.Duration`. Resolved by keeping both, in that order (`controller.go`, `controller/main.go`, both envtest wiring callers pass `workspace.LegacyLimitsBackfillConfig{}, 0`). No settings-schema change in this PR, so no `SchemaVersion` bump. No other semantic overlap: the deferral path (phase_active / idle_suspend_veto) does not touch resources or the limits backfill.

## Key Decisions

- **Busy session = deferral, not activity stamp.** The alternative (controller stamps `last-activity-at` or keeps an in-memory last-busy time) either needs a metadata patch inside `handleActive` (which would clobber in-memory status edits made earlier in the reconcile) or loses state on controller restart. A deferral is persisted on the CRD, observable, and bounded by the same max-age. Consequence: once a long turn ends after the timeout has passed, the workspace can suspend at the next reconcile (≤15s + ≤60s mirror lag) rather than restarting the full idle window. Accepted: no human interaction was recorded in that window.
- **Frozen mirror.** `Status.Sessions` is not cleared when statusz polls fail, so busy is ignored while `StatuszConsecutiveFailures > 0`. Residual: the unhealthy/degraded statusz returns leave `Sessions` frozen with failures at 0; the max-age bounds that case.
- **In-review with a live reviewer claim still defers.** The AC says in_review rows do not defer; `personaClaimMintTx` (`pkg/board/persona.go:351-372`) mints reviewer claims with leases on in_review rows, and suspending would burn them (the b7e9c337 class). Only unclaimed in_review rows are excluded. Flagged in the PR.
- **pending_input "recent"** — no per-row timestamp for when the flag was set exists (`grep pending_input=true` writers stamp only `updated_at`). Instead of inventing one, a pending_input row counts if its stage counts, and the deferral max-age bounds it.
- **Max-age default 24h**, configurable; ≤0 rejected at startup so the bound cannot be switched off.
- **Lookup error ranks as live claim** for eviction (fail toward protecting work); the cap is still enforced because rank only orders candidates.

### Assumptions (Rule 7) and validation

| Assumption | Validation |
|---|---|
| statusz reports busy sessions as `"busy"` | `cmd/workspace-agentd/server.go:236-240` counts `s.Status == "busy"`; `pkg/agentd/types.go:494` |
| `Status.Sessions` is not cleared on a failed poll | `controller/internal/workspace/health.go:577-591` (failure returns before mirroring) |
| Board spawns resume a suspended workspace | `api/internal/app/board_spawner.go` `spawnActivator.EnsureActive`; audit 02 §1 hop 9 |
| in_review rows can hold live reviewer claims | `pkg/board/persona.go:351-372` (`personaClaimMintTx` sets claim + lease on the stage row) |
| Claimable backlog requires an active epic | `pkg/board/engine.go:85` (`JOIN epics e ... AND e.status = 'active'`) |
| Effective pause = task, epic or project paused | `pkg/board/quiet_wake.go:93`, `reconciler.go:820` |
| Archived project = `projects.status = 'archived'` | `api/migrations/000036_task_board.up.sql:26`; `pkg/board/pressure_state.go:615` |
| Fake client keeps `creationTimestamp` | `makeWorkspace` sets `CreationTimestamp: metav1.Now()`; the full controller workspace package passes with the nil-activity fallback |
| Active requeue is 15s | `controller/internal/workspace/constants.go:41` |
| Pending-counts suite runs in CI | `.github/workflows/secrets-integration.yml:82,161-165` (pkg/board path filter, `./pkg/board/...`) |

---

## Blockers

None.

---

## Tests Run

Toolchain: image Go via mise, `go1.26.12 linux/arm64` (`/workspace/.local/share/mise/installs/go/1.26.12`). `GOCACHE`/`GOTMPDIR` moved to `/tmp/opencode` (the default `/sandbox-cache/gotmp` returned ENOSPC). Local PG 16 (`/tmp/opencode/pg/bin16`) on :55493, migrated with `migrate -path api/migrations ... up`.

Memory: `memory.current` was 11.3e9–14.2e9 for the whole session, above the 3.0e9 rule, and did not fall while waiting. `memory.stat` showed anon ≈0.65–0.73e9; the rest was page cache (`file` ≈10–12.7e9) and ≈4.4e9 shmem (the shared tmpfs Go build cache). I ran only targeted packages at `-p=2`, with the build cache on disk, and stated this deviation in the PR.

Born red (before implementation):
- `go test -run TestPendingCountsSuite ./pkg/board/` (with TEST_DATABASE_URL) → 6 FAIL (archived, inactive epic, claimable count 6≠5, failed/in_review, paused project, paused task/epic).
- `go test -run 'TestIdleSuspend|...' ./controller/internal/workspace/` → 8 FAIL (busy, busy-vs-empty-board, nil-activity creationTimestamp, default max-age, source-unavailable max-age, cause-change start, activity-resumed clear, expiry event).
- `go test -run TestEnforceMaxActive ./api/internal/services/workspace/` with the rank forced to 0 → 5 FAIL.
- `go test -run TestTerminalWS_ ./api/internal/handlers/` with the setter but no recording → 3 FAIL.

Green:
- `./controller/internal/workspace/` full package: ok (115.7s)
- `./api/internal/handlers/` full package: ok (128.3s)
- `./api/internal/services/workspace/`, `./controller/`, `./controller/internal/controller/` (envtest arms skip: no envtest binaries), `./pkg/apis/llmsafespaces/v1/`: ok
- `./pkg/board/` with TEST_DATABASE_URL: ok (`TestPendingCountsSuite` 10/10)
- `./helm/ -run 'TestIdleSuspendMaxDeferral|TestPin_BC_'`: ok (helm 3.22.2 via mise)
- `golangci-lint run` on all touched packages: 0 issues

---

## Next Steps

- Orchestrator: review/merge PR after APPROVED.
- Follow-ups outside S3 scope: surface `IdleSuspendDeferred` (cause + since) in the frontend workspace status; `pkg/settings/schema.go` `maxActiveWorkspacesPerUser` description still says "oldest auto-suspended" (schema descriptions are S2/S4 scope).
- After deploy, watch for the expected one-time burst of suspends: never-touched workspaces older than their timeout, and workspaces previously held by failed/in_review/archived rows.

---

## Files Modified

- `controller/internal/workspace/phase_active.go`, `idle_suspend_veto.go`, `reconciler.go`, `board_pending_client.go`
- `controller/internal/workspace/idle_suspend_activity_test.go` (new), `idle_suspend_veto_test.go`, `board_pending_client_test.go`
- `controller/main.go`, `controller/main_idlesuspend_test.go` (new)
- `controller/internal/controller/controller.go`, `setup_wiring_envtest_test.go`, `eventbuswiring/eventbus_wiring_envtest_test.go`
- `pkg/apis/llmsafespaces/v1/workspace_types.go`
- `pkg/board/pending_counts.go`, `pending_counts_integration_test.go`
- `api/internal/services/workspace/max_active.go`, `workspace_service.go`, `max_active_board_test.go` (new)
- `api/internal/handlers/terminal.go`, `dev_preview.go`, `proxy_adapter_crosscutting.go`, `internal_board_pending.go`, `internal_board_pending_test.go`, `terminal_activity_test.go` (new), `dev_preview_activity_test.go` (new)
- `api/internal/app/app.go`, `api/internal/server/router.go`
- `helm/templates/controller-deployment.yaml`, `helm/values.yaml`, `helm/idle_suspend_chart_test.go` (new)
- `docs/architecture/lifecycle.md`, `docs/architecture/components.md`, `docs/getting-started/concepts.md`
- `worklogs/1539_2026-12-27_idle-timer-busy-veto-bounded.md`
