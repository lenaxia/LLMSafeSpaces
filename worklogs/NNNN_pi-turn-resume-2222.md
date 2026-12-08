# Worklog: 2222 gap 4 — pi turn auto-resume (the last feature-parity gap)

**Date:** 2026-12-07
**Session:** Implementation + review for issue #2222 gap 4 (task tsk-dawning-leopard-wounds, epic #2164): the pi twin of #1732's turn-resume supervisor — a mid-turn pi pod restart no longer loses the turn.
**Status:** Complete

---

## Objective

Issue #2222 gap 4 (the parity audit's 1-2 week gap). When an opencode pod's provider stream is severed mid-generation, `turnResumeSupervisor` (turn_resume.go, armed at main.go:263 / sidecar_mode.go:248) sees the wire event (assistant finish `unknown`, no `session.error`) and re-prompts the session once — the user keeps their turn. When a **pi** pod restarts mid-turn, nothing re-drives: the per-session event stream dies with the child, the aggregator dies with the main container, the orphan sweep folds the in-flight tool parts as honestly aborted, and the turn is LOST — the user's session shows their prompt, no response, forever.

The asymmetry is structural: on pi the interruption produces **no events** — the stream's death *is* the interruption. The only witness that survives the restart is the durable harness state: the session `.jsonl` file.

**Deliverable:** detect the interrupted turn from the durable harness state, re-drive it from the last persisted point, verify the user sees the continuation.

---

## Design

### Detection — the durable-tail classifier (`pkg/agent/pi/turntail.go`)

`Adapter.ReadTurnTail` streams the persisted session file (the FILE surface — `Transport.OpenSessionFile`, the bridge's `GET /v1/pi/sessions/{id}/file`; never the RPC surface, never a child attach: the #2165 pump ruling — a per-row child is ~79 MiB) and classifies the active branch's last turn:

| durable tail | verdict |
|---|---|
| `user` entry | **interrupted** — the prompt persisted (the run starts by persisting it; message-types.md) and no assistant response ever landed |
| `toolResult` / `bashExecution` entry | **interrupted** — results fed back, the loop owes the next assistant message |
| `assistant` with a `toolCall` block | **interrupted** — a tool-using assistant message is never terminal (results feed back; the run settles only on a tool-less message) |
| `assistant` with `stopReason:"aborted"` | **user-abort marker — never resumed** (the #1732 amendment's hard rule; on pi the marker is DURABLE, so the rule needs no event ledger) |
| `assistant` with `stopReason:"error"` | error marker — never resumed |
| `assistant` tool-less (any other stopReason) | clean — the settled run's shape |
| only maintenance entries (renames, compaction, model switches, system loadout — walking back past them) | no turn signal — never resumed |

The abort classification mirrors #1732's wire asymmetry (USER ABORT emits `MessageAbortedError` BEFORE the idle burst; INFRA CUT emits nothing) — but reads it off the file, because that is the only thing that survives.

### Re-drive — the supervisor (`cmd/workspace-agentd/turn_resume_pi.go`)

`piTurnResumeSupervisor` scans the store and fires the same bounded prompt #1732 fires:

- **Parity, verbatim**: the RESUME text is `TurnResumeText` (the fixed audit line — infra-loss never masquerades as silent user action); the BOUNDS are `ResumeCooldown` (10m) + `ResumeHourlyCap` (3/h rolling) — a crash-looping pod cannot hot-loop resumes; the KILL-SWITCH is the shared `AGENTD_TURN_AUTO_RESUME=0` env knob, gated at the sidecar's arming site beside both opencode legs; the METRIC is the shared `workspace_agentd_turn_resumes_total` counter; the ledger stamps only SUCCESSFUL prompts (a wedged bridge stays eligible).
- **Detection cadence** (where the harnesses must differ): scan-based, not event-fed — an interruption produces no pi events. The BOOT leg waits for the bridge (bounded 5m; the kubelet starts the main container after this sidecar's startup probe) and scans once — the pod-restart case. The CADENCE leg re-scans every 30s — the main-container-restart case a surviving sidecar observes (a pi pod's generation signal never fires: the supervisor-status `ChildPID` is always 0 under per-session pi, so the opencode generation-reseed edge has no pi twin to hook).
- **Scan cost**: the list is the bridge's session-dir scan; a session file whose mtime is unchanged since its last CLEAN classification is not re-read (the steady-state pass reads nothing); interrupted tails always re-read (the retry arm).
- **Gates per session**: live-busy (the bridge's LIVE `/v1/pi/status` — the aggregator's own truth — with the poller-store map as the degraded fallback; a live turn is never double-prompted, re-checked at fire time to narrow the started-turn race to the child's own persist→agent_start gap), staleness (the tail's own timestamp within 30m — the interruption is tied to a restart; an hours-old tail is a turn the user left behind, and auto-resuming it would be surprise, not parity), then the cooldown/budget ledger.
- **The re-prompt**: `bootstrapFeed` arms the pump subscription BEFORE the prompt (the 2026-12-07 first-turn fix's discipline — the resumed turn's records reach the authority's ordered ABI stream from the first line, which is what "the user sees the continuation" means mechanically), then `Adapter.SendAsync` — admit-and-schedule, the same shape `OpenCodeClient.ResumeTurn` holds.

### Arming (`sidecar_mode.go`, the pi branch only)

`wirePiSidecarAuthority`'s seam is now captured (`sidecarAuthority, piSeam = …`) and the supervisor arms under the kill-switch, exactly where the else-branch arms the opencode sidecar leg. The opencode legs (main.go:263, sidecar_mode.go:247) are untouched — pinned byte-for-byte by the new source pin.

### Rig (`pi_fake_test.go`, one addition)

The fake's prompt handler now ALSO appends the real session-format `user` entry to the persisted `.jsonl` (production pi persists the user message entry to the session FILE at the run start — the fake previously grew only the get_entries surface, leaving the file surface reading empty). Additive; no existing test reads persist-file contents (verified: the only persist-dir assertions are non-empty checks).

---

## Evidence

- **Born-red core** (`TestPiTurnInterruptedByRestartAutoResumes`): the pre-restart world is REAL — a second bridge whose children die mid-turn (`PI_FAKE_SUICIDE_ON_PROMPT`: prompt → user entry persisted → exit before any assistant response or settle), then the post-restart sidecar over the same fixture world scans the durable tail: ONE resume prompt lands (the audit text persisted as a user entry), and the authority's ordered ABI stream — the chat's surface — carries the continuation (busy → the assistant message → idle), not an abort. Mutation-verified red (the fire arm disabled → the pin fails).
- **The amendment's hard rule** (`TestPiTurnAbortedMarkerNeverAutoResumes`): the durable abort marker never auto-resumes. Clean (`…CleanTail…`) and stale (`…StaleTail…`) tails stay untouched. A live turn is never double-prompted (`…LiveTurnNeverDoublePrompts`).
- **The boot leg** (`TestPiTurnResumeBootLegScansWhenBridgeAnswers`): the starter scans as soon as the bridge answers — the restart case is the boot, not the cadence.
- **The wiring** (`TestPiTurnResumeWiringPinned`): the source pin (the sidecar_generation_pin_test.go discipline) holds the pi arming AND both opencode legs' #1732 wiring byte-for-byte — the parity pin.
- **The classifier** (`pkg/agent/pi/turntail_test.go`): every interrupted shape, every never-resume marker, and the REAL recorded fixtures (`fixture_session.jsonl` → clean: its terminal `stop`-reasoned assistant; `rich_session.jsonl` → tool_loop: its toolResult tail) — plus the adapter surface (file read, no attach; the typed gone sentinel).
- `make fmt-check` clean for the change (the only gofmt offender in the tree is the UNTRACKED `api/internal/services/asknotify/asknotify.go` — another task's in-flight residue in this shared checkout, not part of this diff); `go build`/`go vet` clean (whole repo); the full `pkg/agent/pi` suite green; the full `cmd/workspace-agentd` suite green except `TestSupervisePiSubprocess_GracefulShutdown`/`_RepeatSignalExitsAtOnce` — both fail with `control socket 127.0.0.1:4099: address already in use`, an ENVIRONMENTAL bind conflict (this sandbox's own live pod agentd holds 4099): proven pre-existing by running the same test on the PRISTINE `2204-s8-reclaim-wt` worktree (no changes of mine), where it fails identically. The new pins also pass under `-race`.

---

## Rebase note

The branch is cut from `origin/main` (12 commits ahead of the stale local checkout this work started in; my two modified files had no upstream divergence). CHANGELOG's `[Unreleased]` carried main's new #2219 section — resolved additively. All suites re-verified green on the rebased base.

---

## Review

- r1 (AI reviewer merry-woodland-pricks, verdict FAIL — all findings addressed):
  - **blocker (lint)**: `contextcheck` — `resume` built its prompt ctx off `context.Background()` instead of the scan's ctx; `staticcheck QF1001` — the core pin's collector loop needed De Morgan. Fixed: `resume(ctx, sessionID)` derives `context.WithTimeout(ctx, …)` (a scan-budget expiry mid-prompt aborts it and the failure ledger owns the backoff); the loop reads `for (!sawBusy || !sawAssistant || !sawIdle) && …`.
  - **major (the failure arm had no ledger — the hot loop)**: a persistently failing `SendAsync` re-admitted every 30s cadence pass for the whole 30m staleness window (~60 attach-and-fail attempts, no give-up, no escalation) while the opencode twin this PR claims parity with carries #2045 R4. Fixed: `notePromptFailure` — a failed prompt backs off one full `ResumeCooldown` (the scan cadence would otherwise re-admit a wedged bridge every pass); successes and failures share the hourly attempt cap (the give-up bound — a persistently failing bridge exhausts the same budget a healthy one does); the cap-th failure escalates to ERROR with `wedge_suspect=true` and feeds the admission canary (timeout-class failures feed the strike ring via `classifyAdmission`, the same watch the opencode supervisor holds). Born-red `TestPiTurnResumePromptFailureDoesNotHotLoop` (stub bridge, fake clock, mutation-verified red: removing the backoff gate reddens it).
  - **major (dependency-failure coverage absent)**: every pin ran against a live bridge. Fixed: a STUB bridge rig (deterministic 502s per route, no children) + `TestPiTurnResumeScanStoreFailureDedupsWarn` (Scan=false twice, exactly ONE deduped outage warn, the once-per-OUTAGE contract across a recovery) + `TestPiTurnResumeBootDeadlineHandsOffToCadence` (var seams on the boot wait/tick/cadence — the deadline arm warns once and the cadence leg picks the store up when it recovers). Mutation-verified red (removing the dedup reddens the pin).
  - r1 (re-verify): pending.
