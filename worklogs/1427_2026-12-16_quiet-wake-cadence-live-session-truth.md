# The quiet-threshold wake + the live-vs-restored session truth — turn-idle claim holders starve on the 24h lease, dead sessions hold claims as bare not-founds (tsk-windy-cyclone-weeds)

**Date:** 2026-12-16
**Story:** tsk-windy-cyclone-weeds (prj- defects board)
**Branch:** fix/wake-cadence-live-session-truth (worktree /workspace/wt-wake-cadence, off origin/main @ 83147ecc3 after rebase)

## The evidence

2026-12-16, fleet-wide:

1. **WAKE STARVATION** — seven worker sessions completed turns and went idle 13–28 minutes; their next turns never started. Every wake arm the board owns keys on lease-DUE rows (the rc1 victim scan: `lease_expires_at < now()`), so when the deployed lease stretched to 24h (the 0.44.50 lease-TTL change) the nudge cadence silently stretched to ONE DAY. Workers starved for hours between turns; the orchestrator manually woke four (the turns resumed immediately — the wake delivery mechanism itself works).
2. **DEAD-SESSION CLAIM HOLDERS** — three board rows' assignee_session fields pointed at sessions whose metadata persisted in the session index but whose live processes died in the compute refresh; send_message returned the bare `session not found in this workspace`. The claims were held by unresolvable sessions; the rows stalled until re-arm.

## Deliverables → what landed

### D1 — the quiet-threshold wake (`pkg/board/quiet_wake.go` NEW)

A claim holder whose WORKER activity has been quiet past `QuietWakeThreshold` (engine config, default **15m**, `LLMSAFESPACES_BOARD_QUIETWAKESECONDS`, **negative = the explicit disable** — the pre-fix posture lives as the born-red's control arm) receives a CONTINUE sentinel — **independent of the lease TTL in BOTH directions**:

- the candidate scan is the victim scan's exact complement (`lease_expires_at IS NOT NULL AND > now()`): due rows stay the ladder's, live-lease rows are the quiet wake's;
- the stamp (`stampQuietWakeTx`) writes nudge_id/nudged_at/the store-native ordinal anchor and **never touches lease_expires_at** (no GREATEST extension, no due-mark);
- the re-wake cadence IS the threshold: a fresh sentinel blocks a second wake; one aged past the threshold re-arms with a fresh nudge id — a bounded wake-every-N-minutes, never a per-sweep storm, never silent;
- the sentinel rides the SAME nudger seam (bus-first, V1 fast-fail) with `Reason=quiet_wake`; the prose (`leaseNudgeText`) renders the continue/resume instruction — "your own transcript carries your context — assess, never restart; keep working / move the stage / declare failure / board_wait" — no heartbeat choreography (the between-turns wake asks for WORK, not a wedge response);
- guards, each inherited from a ruling: unknown quiet NEVER alerts (fail toward silence, #2047's contract); a derived-busy holder is never woken (a mid-turn attestation is alive, the 2026-10-29 ruling); suspended workspaces' candidates are skipped (the freeze's philosophy — no nudge into a torn-down pod); pending_input/paused rows excluded (the victims scan's own guards).

The pass hooks the reconciler's Sweep directly after RC1 (`fpQuietWakePost` fault for the pins), bounded (LIMIT 64, the ladder's `boardNudgeDeliveryConcurrency` semaphore), with its own always-on counter (`board_quiet_wakes_total`, accessor `QuietWakesCounter`) and `SweepResult.QuietWakes`.

### D2 — live-vs-restored session truth (`pkg/board/live.go` NEW + `api/internal/app/board_live_source.go` NEW)

The session index's operational truth, surfaced:

- the engine seam `AssigneeLiveSource` (the busy/quiet house pattern: POOR, PURE, batched, nil = inert) and the read-edge decorate pass stamping `Task.AssigneeLiveState` (`live | restored | gone`, absent = unknown) beside the busy/quiet passes — the board rows' assignee fields carry the state (openapi `assigneeLiveState` added);
- the production adapter answers from POSITIVE evidence only: tombstoned index row → `gone`; Suspending/Suspended workspace (the phase cache) → `restored` (PVC-persisted until resume); derived-busy → `live` (a mid-turn attestation IS a live process); wsstate ACTIVE-set membership → `live` (30m auto-recovery TTL + the boot-epoch converge pass keep the set honest across pod restarts); indexed with no live evidence under a running workspace → `restored` (the compute-refresh class); unindexed/degraded → UNKNOWN (never a fabricated label).

### D3 — the wake-to-restored contract + the dead-claim compose (`api/internal/app/board_wake_restore.go` NEW)

A wake whose delivery fails either RESUMES or fails LOUDLY — never the bare not-found:

- the nudger's classify-on-failure leg (`boardWakeRestorer.recoverNudge`): a suspended workspace → `EnsureActive` (restore-from-PVC via the spawner's own activator, 90s budget) → ONE re-send; the not-found class on a running workspace → the LOUD wrap (`boardWakeLoudError`: "indexed-but-not-running (RESTORED — PVC-persisted metadata, no attested live process): resume the workspace or re-arm the claim") with `%w` preserving every downstream classification; ambiguous errors pass through UNCHANGED (the engine's undecidable-delivery contract);
- the engine's delivery-failure reclaim now carries the VERBATIM cause on the reclaim audit row (`reclaimFailedNudgeTx` gained the `cause` param + a bounded `cause` payload field; `boundedCause` helper) — the trail, not just a warn log, carries why a claim ended;
- compose with the resume-time lease reconcile (tsk-open-moonlight-strolls): the quiet wake's failed-delivery reclaim re-arms dead-session claims MID-RUN (this leg), while the resume-time reconcile reaps them at resume (that task) — the two arms are independent reclaim lanes over the same dead-claim class; the quiet wake needs no coordination from the resume path.

## Assumptions, stated and validated (Rule 7)

| # | Assumption | Validation |
|---|---|---|
| 1 | The wake-cadence defect keys on the victim scan's due predicate: with a 24h deployed lease, no arm sees a turn-idle holder until expiry. | Read: `pkg/board/reconciler.go` rc1Reclaims' scan (`lease_expires_at IS NULL OR < now()`), every renewal arm sourced lease-due; `api/internal/config` default leaseSeconds=2700 vs the evidence's deployed 24h (the DEPLOYED value is the evidence's claim — not re-provable from this sandbox; the fix is independent of the value). |
| 2 | The #2047 quiet clock is a valid turn-idleness truth (worker frames stamp it; a turn-idle session's quiet grows; a mid-turn session holds a busy attestation). | Read: `board_quiet_source.go` + `quiet.go` (the #2047 contract verbatim); pinned QW-B (busy never wakes, unknown never alerts). |
| 3 | The wake stamp must NOT write the lease (independence both ways): the GREATEST-extension in `stampLadderNudgeTx` would extend a due-soon lease and change the ladder's ownership. | Read: stampLadderNudgeTx; pinned QW-A (the 24h lease unchanged to within 1h of +24h after the wake). |
| 4 | The wsstate ACTIVE set is a defensible live signal: 30m auto-recovery TTL (`DefaultActiveSessTTL`) + the boot-epoch converge pass (`proxy_state_converge.go` clears proven-pre-boot entries from the new statusz) bound the stale-live window to the convergence lag. | Read both files; the known fault window (live-but-idle >30m with no boot proof reads restored) is DOCUMENTED in the adapter header — honest (no live evidence), and the wake DELIVERY, not the label, is the contract. |
| 5 | The quiet pass and the ladder never double-nudge one row in one cycle: the complement predicate + the wake-window guard (fresh sentinel blocks; the ladder's stamp is fresh). | Read both scans' predicates; pinned QW-C (a due row takes ONLY the ladder's sentinel) and QW-D (a fresh sentinel blocks). The residual race (a row flipping due between the two scans) is benign: two sentinels in one episode family, the stamp's WHERE re-check collapses the write. |
| 6 | A failed wake delivery must reclaim (not retry-forever): the delivery-failure arm's semantics (undecidable → wall-clock honest path) already own the ladder's nudges. | Read: reclaimFailedNudgeTx's doc + the S8 deposal; pinned QW-F (the claim clears, the cause rides the trail). |

## TDD — born-red

- **QW-A** is the born-red incident shape in ONE test: the arm DISABLED (the pre-fix posture, threshold negative) delivers NOTHING for a 24h-lease idle holder (the starvation, asserted); the same shape with the arm armed delivers exactly ONE continue sentinel with `Reason=quiet_wake`. Mutation-verified by the two postures sharing one test body — the disabled leg IS the pre-fix world.
- **QW-B/C/D/E/F** pin the guards, the ownership split, the re-wake cadence, the suspension skip, and the dead-claim reclaim (the LOUD cause on the audit row asserted by payload text).
- The app-side pins: `TestQuietWakeText_*` (the prose + the unchanged lease-nudge arm + unknown-Reason degradation), `TestWakeRestorer_*` (resume-then-deliver success; resume-failure loud; resume-landed-but-still-failing loud; the bare-not-found kill with the remediation; ambiguous passthrough; nil restorer passthrough — all green locally), `TestHubLiveAssignees_*` (the truth table + the inert posture, testharness-gated).
- pkg/board integration pins are `-tags integration` (the repo's Postgres contract — this sandbox has no PG server; CI's Postgres service is the runner: the suite is the PR's CI green).

## Gates (as run in this sandbox)

- `go build ./api/... ./pkg/board/ ./cmd/...` — clean.
- `go vet ./pkg/board/ ./api/... ./cmd/workspace-agentd/` — clean (untagged + `-tags integration`).
- `gofmt -l` — clean.
- Unit (local, no PG): the app unit pins above — PASS (`TestQuietWakeText|TestLeaseNudgeText|TestWakeRestorer`).
- Full suites (`./api/internal/app/ ./api/internal/config/ ./pkg/board/ ./api/internal/handlers/`) — see the PR's CI run for the PG-gated legs; the local untagged run's verdict recorded at hand-off.

## Files

- `pkg/board/`: `quiet_wake.go` (NEW), `live.go` (NEW), `board.go` (QuietWakeThreshold + the default helper), `liveness.go` (NudgeReasonQuietWake), `ladder_metrics.go` (board_quiet_wakes_total + accessor), `reconciler.go` (the Sweep hook + fpQuietWakePost + nudgeOrdinalAnchorTx extraction + reclaimFailedNudgeTx cause), `rows.go` (AssigneeLiveState + SweepResult.QuietWakes), `service.go` (liveSrc field), `reads.go` (the decorate call sites), `quiet_wake_integration_test.go` (NEW).
- `api/internal/app/`: `board_live_source.go` (NEW), `board_wake_restore.go` (NEW), `board_liveness.go` (the quiet prose + the restorer in the nudger + the hub's live legs), `app.go` (the wiring), `board_live_source_test.go` (NEW), `board_quiet_wake_compose_test.go` (NEW), `board_wake_restore_test.go` (NEW).
- `api/internal/config/config.go` (+ `config_test.go` mirror): QuietWakeSeconds + env + default 900.
- `api/internal/handlers/proxy_connections.go`: the exported StateStore accessor (the live leg's active-set consult).
- `sdks/openapi.yaml`: the `assigneeLiveState` field.
- `CHANGELOG.md`, `COORDINATE.md`, this worklog.
