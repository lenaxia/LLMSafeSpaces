# Worklog NNNN (sentinel) — the review-findings response leg (tsk-profound-trinket-prosper)

- **Date**: 2026-12-20
- **Task**: tsk-profound-trinket-prosper — the #2391 wake-cadence reconciliation takeover, leg 3 (the review round 0 findings on PR #2428)
- **Branch**: `fix/wake-cadence-live-session-truth`, worktree `/workspace/wt-2420-wake-cadence`
- **PR**: #2428 (Refs #2420 + #2391) — review round 0 returned **CHANGES_REQUESTED** (3 findings, on head `ed4579091`, run 50582703696)
- **Charter**: address the review, re-push with lease, re-request the AI reviewer, never self-merge.

## 0. Inheritance verification (the salvage handoff — verify first, never restart)

The charter envelope carried a SALVAGE HANDOFF: a prior attempt was deposed holding pushed work, pointer = branch `fix/wake-cadence-live-session-truth`, PR **2428**, last known head `5a5a4087660e`, state "exhaustion-salvage". Verified first-hand, point by point:

- `origin/fix/wake-cadence-live-session-truth` tip = `5a5a40876` (`fix(board,workspace-agentd): the quiet wake's Reason crosses the bus payload…`) — **matches the pointer's head verbatim**. PR #2428's `headRefOid` = `5a5a4087660e…` — matches.
- The local worktree's branch tip = `2acd0e49a` — the SAME four lane commits (identical subjects) **re-picked onto the CURRENT main tip** `7942c932c`: `git merge-base 2acd0e49a origin/main` == `7942c932c` == `origin/main` head, i.e. the local branch is strictly main + the lane. The decisive drift check: `git diff 5a5a40876 2acd0e49a --stat` is **file-for-file identical to `git diff 4015dd2f4 7942c932c --stat`** (exactly main's delta between the remote branch's base and today's main) — **zero lane-content drift**; the re-rebase was faithful and simply unpushed.
- The worktree carried **uncommitted changes** (6 modified files + 1 untracked) — the prior attempt was mid-flight on review findings 2 and 3. Verified complete (not half-done) before anything was committed: see §2/§3.
- The worktree stash (`stash@{0} On feat/2307-application: reviewer: residue during head verification`) is a FOREIGN lane's residue — left untouched.
- Verdict: INHERITED and verified; nothing restarted, nothing redone.

## 1. The review round 0 findings → the response map

The round-0 ledger (3 findings, verdict request-changes) and where each fix lives:

| # | class | finding | fix vehicle |
|---|-------|---------|-------------|
| 1 | correctness (`bus-quietwake-wrong-prose`) | on bus-armed deploys the quiet wake's `Reason` never crossed `eventbus.LeaseNudgePayload`, so the pod-side `composeLeaseNudge` rendered the heartbeat-lapse prose unconditionally — the heartbeat-orbit class the quiet arm exists to end | **commit `2acd0e49a` / pushed head `5a5a40876`** (the previous leg): the payload carries `reason`, the consumer prefers it (unknown reasons keep the heartbeat prose default), pins `TestQuietWakeReasonCrossesTheBusPayload` (app) + `TestLeaseBusConsumer_QuietWakeRendersContinueProse` (cmd/workspace-agentd) + the pkg/eventbus payload-parity pin |
| 2 | robustness (`live-active-degraded-restored`) | a degraded ACTIVE-set consult (Redis outage / the 2s observe budget expiring) was indistinguishable from a genuinely-empty set — every indexed holder under a running workspace fabricated `restored` | **this leg, was uncommitted in the worktree** (§2) |
| 3 | docs-truth (`config-quietwake-disable-undeliverable`) | the knob's "<=0 disables" comment is env-unreachable (`envInt` rejects ≤0, pinned by `TestBoardEnvOverrides_R6_InvalidIgnored`) and the knob had no chart wiring | **this leg, was uncommitted in the worktree** (§3) |

## 2. Finding 2 — the dark-consult contract (line-by-line)

The shape mirrors the sibling busy seam's `(value, known)` degradation contract:

1. **`api/internal/app/board_live_source.go`**
   - `boardActiveSessions` signature: `map[string]bool` → `(map[string]bool, bool)` — `known=false` is the DARK answer ("cannot ask"), never conflated with a healthy empty set ("asked, none"). Header prose rewritten to the contract (a dark consult must never read as genuinely-empty; classify renders UNKNOWN; the next read retries).
   - The per-call cache's entry type `boardActiveConsult{set, known}` — **the dark answer is cached per-call too** (one consult per distinct workspace per read, dark or not — the N+1 bound holds on the degraded path).
   - `classify`: on `!consult.known` the row returns `("", false)` → **UNKNOWN (absent from the answer map)** — the restored fallthrough's premise ("no live evidence") does not hold when the consult could not be asked. A **loud warn once per workspace per read** guards the degraded path from looking like a correct read.
   - Precedence UNTOUCHED: tombstoned → gone; unindexed → unknown; suspended → restored; busy → live; ACTIVE set → live; dark consult → unknown; healthy-no-evidence → restored. `TestHubLiveAssignees_TruthTable`'s closure updated to the new signature (always `known=true` — the healthy path byte-identical in behavior).
2. **`api/internal/app/app.go`** — the wiring closure gates on the store's OWN health before consulting: `st := proxyHandler.StateStore()`; `st == nil → (nil, false)`; `st.Ping(ctx) != nil → (nil, false)` (GetActiveSessions swallows backend errors by contract, so the ping is the only honest dark-signal; `wsstate.Store` has had `Ping(ctx) error` since the interface was cut — both Redis and in-memory stores implement it). Only then the SMEMBERS consult, mapped to `(set, true)`.
3. **`api/internal/app/board_live_source_test.go`** — the born-red pin **`TestHubLiveAssignees_DegradedActiveConsultRendersUnknown`** scripts the dark consult and asserts all three directions: dark → the row is UNKNOWN (absent — never the fabricated restored label) with the consult cached per-call (exactly 1 call); the busy leg still attests live past the dark consult (precedence untouched); a healthy empty set still renders `restored` (the honest no-evidence posture unchanged).

## 3. Finding 3 — the documented disable posture + the chart wiring (line-by-line)

1. **`api/internal/config/config.go`** — the `LLMSAFESPACES_BOARD_QUIETWAKESECONDS` env-doc line corrected to the truth: the env override **REJECTS ≤0** (the R6 invalid-ignored contract — a non-positive env value never clobbers the base), so the DISABLE posture is **config-yaml-only** (an explicit `quietWakeSeconds <= 0` maps to the engine's disabled arm `quietWakeThresholdOf`); chart values → env thread POSITIVE overrides. No behavioral change — doc-truth only.
2. **`helm/values.yaml`** — `board.quietWakeSeconds: 900` added beside `resumeReconcileGraceSeconds` (the sibling pattern), with the same doc-truth prose (env rejects ≤0; the chart surface tunes positive values; never a silent no-op knob).
3. **`helm/templates/api-deployment.yaml`** — the `LLMSAFESPACES_BOARD_QUIETWAKESECONDS` env line, `{{ dig "quietWakeSeconds" 900 .Values.board | quote }}` (the `deadClaimGraceSeconds`/`resumeReconcileGraceSeconds` pattern verbatim; the dig default = the loader's armed literal).
4. **`helm/board_quiet_wake_chart_test.go`** (NEW) — the render pins: `TestBoardQuietWake_ChartDefaultRenders` (untouched section → `900`, matching the loader default) and `TestBoardQuietWake_OverridesThread` (`board.quietWakeSeconds: 1800` → env `1800` — the documented chart surface must actually reach the env, the #2265-M2 silent-no-op-knob class).

## 4. The local gate (honest, per-package)

- `go build ./api/... ./pkg/... ./cmd/...` — exit 0; `gofmt -l` on every touched Go file — clean; `go vet` (app/config/helm/eventbus/agentd) — clean.
- `go test ./api/internal/config/ -count=1` — **ok** 0.025s (the round-trip pins, both structs' suites, R6 + engine wiring).
- `go test ./helm/ -run TestBoardQuietWake -count=1` — **ok, 2 SKIP** (the two chart pins require the `helm` binary — NOT on this sandbox's PATH; the package passes with both pins skipped. First written as "PASS" from a grep that couldn't see `--- SKIP` lines; corrected on the re-verify. The pins' EXECUTION arbitrates in CI's helm lane).
- `go test ./api/internal/app/ -run 'QuietWake|WakeRestore|LiveSource|AssigneeLive|BoardWake|BoardSubWake|BoardEnvOverrides|BoardEngineConfig|TestHubLiveAssignees' -count=1` — **ok 0-fail** (incl. F1's `TestQuietWakeReasonCrossesTheBusPayload` + F2's new pin).
- `go test ./pkg/eventbus/ -count=1` — **ok** 2.87s (the payload-parity pin).
- `go test ./cmd/workspace-agentd/ -run TestLeaseBusConsumer -count=1` — **ok** (the bus-path prose pin, F1).
- `go test ./pkg/board/ -count=1` — **ok** 4.43s (full unit suite).
- `go test ./api/internal/services/boardsubwake/ -count=1` — **ok**; `go test ./api/internal/handlers/ -count=1` — **ok** 99.5s (full package; `proxy_connections.go`'s StateStore accessor is on the branch's surface).
- `-race` on the touched classes (app QuietWake|WakeRestore|LiveSource|AssigneeLive|HubLive + agentd LeaseBusConsumer) — **ok**.
- **PG-GATED HONESTY**: the `TestHubLiveAssignees_*` truth-table pins (incl. F2's new pin) and the QW integration pins are `-tags integration`/PG-gated and **SKIP in this sandbox** (client-only PG install, no `TEST_DATABASE_URL` — the recorded environment fact; apt install refused, no root). They COMPILE and the package is green locally; their EXECUTION arbitrates in CI's Postgres Board-suite lane on the pushed head — that lane is the pin's arbiter and is watched before in_review.

## 5. Base truth (the fleet-drift red is gone)

The round-0-era CI red (`TestChart_AppVersion_MatchesLatestRelease`: appVersion 0.44.55 vs CHANGELOG 0.44.56 — classified MAIN-CARRIED on the prior leg) is **resolved on today's base**: `helm/Chart.yaml` `appVersion: "0.44.56"` == the topmost release section `## [0.44.56]` on BOTH this branch and `origin/main`. No chart hand-edit was made (the fleet corrected it release-side, exactly as the prior classification predicted); CI should settle green on this head.

## 6. Landing

- Two commits ride the push: the F2+F3 fix commit (§2/§3) + this record commit (this worklog, the COORDINATE row's leg-3 append, and the re-woken seat's 1454 §8 folded with attribution). No self-merge — the review lane owns the merge.
- Push `--force-with-lease` (the sanctioned rebase re-push; the local branch is the verified re-rebase onto `7942c932c`).
- The fixes note posted on PR #2428 (findings → fixes mapping, the honest gate table) + `/review` posted as an admitted author to re-arm the AI reviewer.
