# Worklog: boot replay resumes every restart-cut turn, whatever the transcript's last role

**Date:** 2026-12-30
**Session:** tsk-vanilla-brochure-reviews. After a restart, turns cut mid-step whose transcript ends in an assistant message were never re-driven.
**Status:** Complete

---

## Objective

On the 2026-12-30 12:51 PT restart of workspace aacdc929, four sessions (ses_d3a64399, ses_d3786bab, ses_d375481c, ses_d3768fc6) ended `aborted: Step interrupted`. `turn_resume_boot_replay.go`'s sweep fires only on a dangling USER tail, so none was resumed until a lease nudge or the orchestrator stepped in.

The goal: after a restart, every turn the restart interrupted is resumed exactly once, whatever the transcript's last role. Key on an authoritative "a turn was in flight at the cut" signal. Never resume a turn the user stopped. Keep the "not a user action" text and the loop guards. Cover opencode and pi, and test a double boot.

---

## Work Completed

### Why the transcript cannot decide

`Step interrupted` is opencode's abort record. It writes the same record for a user's Stop and for its own graceful shutdown on SIGTERM. pi is the same: an assistant entry with `stopReason: "aborted"`, which `pi.ReadTurnTail` reads as the user-abort marker and never resumes. So no transcript-based rule can resume the cut turn and also respect a Stop. agentd can tell the two apart:

- it sees every turn start (busy rising edge in the session-state fold);
- it sees every user Stop (the Act interrupt verb, and now MCP `abort_session`);
- it knows whether its own process outlived the abort.

### The in-flight turn record (`cmd/workspace-agentd/sessionstate/turncut.go`)

`platform/inflight-turns.json` (PVC) holds one row per session, written with the `pending-asks.json` durability discipline (temp file, fsync, rename, dir fsync):

- **Turn start** (busy rising, `turnCutFoldLocked`, hooked at the end of `applyContractLocked`): a row stamped with this process's boot id and the turn's newest user message id. A newer turn replaces any older row.
- **Turn end** (busy falling): the row is deleted, unless the end carried an interruption-class error (abort/interrupt family, or `session.IsAutoResumeEligibleFailure` injected as `Config.TurnCutInfraLoss`; the module seal keeps `sessionstate` off `pkg/session`). Then the row is kept as "ended" and a timer removes it after `TurnCutAttributionWindowDefault` (2 min). If the process outlives the window, the abort was not its death. If it dies inside the window, the row survives: the abort was the cut's own shutdown. This also covers native-sidecar ordering, where the main container's harness aborts first and the sidecar stops after it, inside the 40s termination grace.
- **Declared-timeout fold** (`reconcile.go`): a turn the wedge fold kills ends as `aborted_system`.
- **User Stop** (`actions.go`): latched when the precondition passes, and also on the 502 "a turn is being admitted" refusal (tsk-spatial-coach-picnics). A stale Stop (its turn already ended) latches nothing. `SYSTEM_RESTART` is not a Stop. A Stop that finds no row is held for 30s and latches onto the row the admission creates. A stopped row is kept as a tombstone until the next turn replaces it, so `TurnStopped` stays true across boots.
- **Only this process's rows** are touched by end edges, so the new boot's reseed idles never erase the previous boot's rows before the replay runs.

Boot surface: `BootTurnCuts()` returns the previous process's rows (running at death, or ended inside the window), excluding stopped, already-claimed and older-than-24h rows. `BeginTurnCutReplay` refuses stopped rows, superseded rows, rows with a durable ask (TurnLifecycle A1) and sessions at `TurnCutReplayHourlyCap` (3/h, durable across boots). It persists the claim BEFORE the fire, so a second boot never fires again. `FinishTurnCutReplay` removes the row and counts the replay.

### Consumers

- **opencode** (`turn_resume_boot_replay.go`): Arm 0 (`replayTurnCuts`) runs before the hint and sweep arms, through the same `replayPendingTurn` (TurnResumeText, cooldown/budget, `msg_resume_<instruction>`). One transcript guard: a row still RUNNING whose tail is a settled assistant finish (`stop`/`length`) completed before the cut, and its idle was lost with the process, so it is not replayed. The fallback arms skip sessions Arm 0 adjudicated and sessions with a latched Stop.
- **pi** (`turn_resume_pi.go`): `ReplayTurnCuts` runs in the boot leg before the first tail scan. It skips sessions the bridge reports busy, and fires through `resume` (now returns whether it fired). `Scan` treats a Stop-latched tail as not interrupted.
- **Runtime resumes**: `turnResumeSupervisor.resumeWithIDCtx` and `piTurnResumeSupervisor.resume` refuse while `TurnStopped`. A Stop is never overridden by any auto-resume (the parity half of tsk-spatial-coach-picnics item 4).
- **Wiring**: `main.go` (single container), `sidecar_mode.go` (opencode sidecar supervisor + pi), `setUserStopWitness` for MCP `abort_session` (`mcp_tools.go`), `turnCutJournalOf` (nil-safe adapter).
- **Allowlist**: `inflight-turns.json(.tmp)` added to `sharedmode.PlatformState` and the `TestPlatformFilesOnSharedModeAllowlist` drift guard, plus the sidecar-flip runbook table.

---

## Key Decisions

- **The authoritative signal is agentd's own durable record, not #2627's live-registry proof.** `AttachInterruptedTurn` needs an OPEN tail, and `Step interrupted` CLOSES it. The record is TurnLifecycle.tla's `inflight`, which the model already keeps across `Restart` (`Reconcile` → `aborted_system` → `InfraResume`). Before this change, the implementation lost it with the agentd process.
- **At most once across restarts.** The claim is persisted before the fire. A crash between the claim and the fire loses that one resume, which is preferred to a double fire on pi, where there is no inbox dedupe.
- **Attribution window (2 min) instead of shutdown ordering.** The sidecar cannot see the main container's SIGTERM. A Stop agentd did not witness (the API board aborter's direct adapter path) is resumed only if a restart lands within 2 minutes of it. This is the residual risk, documented here and in the PR.
- **In-place child restarts (agentd survives) are out of scope.** The record's rows expire after the window and the runtime #1732 path keeps that class. Follow-up if wanted: replay at the generation-change edge.
- **Sidecar-opencode has no boot replay pass yet.** That is PR #2712. `sup.turnCuts` is wired, so Arm 0 rides along when #2712's row lands, with no signature change to `runBootTurnReplay`.
- **TLA+ not changed.** The model already assumes the in-flight turn survives a restart. #2712 is rewriting `TurnLifecycle.tla`, so a parallel edit would conflict.

---

## Blockers

None.

---

## Tests Run

- `go test ./cmd/workspace-agentd/sessionstate/ -run 'TestTurnCut|TestPlatformFiles|TestModuleSeal'`: 16 new `TestTurnCut_*` pins pass. They cover: assistant-tail abort resumed once across a double boot, running at death, claim durable before fire, Stop via Act never resumed, Stop latched on a running turn, Stop racing admission, next turn clears the Stop, clean completion, provider error, infra loss, outlived abort expires, new turn supersedes, this boot's end edge leaves the previous row, hourly cap across boots, durable ask refuses, torn file.
- `go test ./cmd/workspace-agentd/ -run 'TestPin_TurnCut|TestTurnCut|TestPin_RR|TestPiTurnResume'`: pass.
  - `TestPin_TurnCut_AssistantTailCutResumedOnce_StoppedNever_DoubleBootOnce` (opencode 2.x frames through the production `ABITranslator`).
  - `TestPin_TurnCut_Pi_AbortedTailCutResumedOnce_StoppedNever_DoubleBootOnce` (real pi bridge + fake children).
  - `TestTurnCut_RuntimeResumeHonorsTheStopLatch`.
- Mutations (file-copy, reverted):
  - Arm 0 disabled → the opencode pin goes red (`[]` has 0 items).
  - The stop gates disabled (sweep skip + runtime gate) → opencode red (2 assertions + runtime pin).
  - pi `ReplayTurnCuts` disabled → red (cut never resumed).
  - pi stop gates disabled → red (stopped turn resumed).
- Full `go test ./cmd/workspace-agentd/sessionstate/` and `./cmd/workspace-agentd/`: see the PR body for the run.
- `golangci-lint run ./cmd/workspace-agentd/... ./pkg/agentd/sharedmode/...`: 0 issues.
- `pkg/agentd/sharedmode` tests fail identically on pristine main in this sandbox (setgid bit on the temp dir, `0x4001c0` vs `0x1c0`). Environmental, not this change.

---

## Next Steps

- When #2712 lands, the sidecar-opencode boot replay gains Arm 0 automatically. Confirm with its `sidecar_boot_turn_replay_test.go`.
- Optional: replay the record at the in-place generation-change edge (agentd survives an opencode child restart).
- tsk-spatial-coach-picnics can build its stop latch on `Authority.NoteUserStop` / `TurnStopped` (item 1's "auto-resume never starts while a user stop intent is latched" now holds for every resume path).

---

## Files Modified

- `cmd/workspace-agentd/sessionstate/turncut.go` (new)
- `cmd/workspace-agentd/sessionstate/turncut_internal_test.go` (new)
- `cmd/workspace-agentd/sessionstate/authority.go`, `projection.go`, `reconcile.go`, `actions.go`, `asks.go`, `platform_allowlist_internal_test.go`
- `cmd/workspace-agentd/turn_cut_wiring.go` (new)
- `cmd/workspace-agentd/turn_resume_turncut_test.go` (new)
- `cmd/workspace-agentd/turn_resume.go`, `turn_resume_boot_replay.go`, `turn_resume_pi.go`, `turn_resume_pi_2222_test.go`
- `cmd/workspace-agentd/main.go`, `sidecar_mode.go`, `mcp_tools.go`, `sessionstate_wiring.go`, `sessionstate_pi_wiring.go`
- `pkg/agentd/sharedmode/sharedmode.go`, `docs/runbooks/sidecar-flip.md`, `CHANGELOG.md`
