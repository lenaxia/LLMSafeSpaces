# Worklog NNNN (sentinel) — the pins' executor restoration leg (tsk-profound-trinket-prosper)

- **Date**: 2026-12-20
- **Task**: tsk-profound-trinket-prosper — the #2391 wake-cadence reconciliation takeover, leg 5 (the review's test-integrity finding on PR #2428)
- **Branch**: `fix/wake-cadence-live-session-truth`, worktree `/workspace/wt-2420-wake-cadence`
- **PR**: #2428 (Refs #2420 + #2391) — round 0 re-review on head `2034873c6e`: the three round-0 findings VERIFIED fixed, ONE remaining finding (`test-integrity`, id `qw-live-pins-never-executed`), verdict request-changes.
- **Charter**: wire the changed behaviour's real-state pins into an EXECUTED battery per the #2411 precedent; name them in the battery's what-shipped header; verify the pins RUN in CI on the pushed head; never self-merge — the review lane owns the merge.

## 0. The finding, and the premise verified first-hand

The reviewer's finding: the changed behaviour's real-state pins — the quiet-wake integration battery (`pkg/board/quiet_wake_integration_test.go`, `TestPin_QW_A…QW_F`) and the app package's live-truth hub family (`api/internal/app/board_live_source_test.go`, `TestHubLiveAssignees_*`, including the round-0 robustness fix's own named regression pin `TestHubLiveAssignees_DegradedActiveConsultRendersUnknown`) — are executed by nobody on the reviewed head, so a scan-guard, stamp-WHERE, or dark-mapping regression lands green everywhere. Verified point by point before fixing (the #2411 discipline: verify the premise first-hand — that round's "landed-but-never-executed" premise was FALSE for the kill-tests lane; here it is TRUE):

- `pkg/board/quiet_wake_integration_test.go` carries `//go:build integration` (line 4) — invisible to EVERY `go test ./...` lane in ci.yml (both Test jobs run untagged `./...`).
- The repo's ONLY PG-backed pkg/board lane is ci.yml's `board-generation-suite` job ("Board suite (PG)"), and its pkg/board step filtered to `-run 'TestBoardSuite/TestGenerationUnhealthy'` (narrowed by #2335/`9ee908f9d`; the #2391-era lane had run the full BoardSuite — worklog 1427's "the QW integration pins green in CI's Postgres lane" claims predate the narrowing) — `TestPin_QW` matched nothing.
- `TestHubLiveAssignees_TruthTable`, `TestHubLiveAssignees_DegradedActiveConsultRendersUnknown`, `TestHubLiveAssignees_UnwiredLegsDegradeToUnknown` (all in the UNTAGGED `board_live_source_test.go`) run only through `livenessPool(t)` → `testharness.New(t)`, which `t.Skipf`s wherever `TEST_DATABASE_URL`/the default DSN is unreachable — and neither Test job carries a postgres service. The degraded-consult pin was born 2026-12-20 (commit `8e68bb585`) and has never executed anywhere.
- Local sandbox: no PG server (pg_isready dead on 5433/5432; the recorded client-only class) — the pins SKIP locally and arbitrate in CI, now by CONSTRUCTION rather than by a lane that doesn't run them.

## 1. The fix — the #2411 precedent mirrored, at the lane that owns the tier

#2411's landed shape (commit `2c8269e1c`): the landed-but-never-executed pin families were wired into the EXECUTED battery that owns their tier (the tier-1 Makefile battery, name-scoped), the what-shipped record named them, and the round taught two lessons kept verbatim here: (a) a workflow edit can go dark on a YAML-parse break — `yaml.safe_load` verified; (b) every named family must be proven to actually run (the r1 rule — no silent no-match green).

The changed behaviour's real-state pins are PG-GATED — their tier is the Board-suite (PG) lane (the reviewer's prescribed fix vehicle, which is also the lane the author's own PG-GATED HONESTY note in worklog 1460 §4 wrongly claimed was their arbiter). ci.yml's `board-generation-suite` job:

1. **The job's what-shipped header names the families**: `name: Board suite (PG) — generation-health + quiet-wake + live-truth pins + chaos chain`; the comment block gains the executor-restoration paragraph (the finding's shape: the battery is integration-tagged, the hub family skips without a postgres service, the #2411 precedent, the filter staying name-scoped so the BoardSuite's legacy families remain unactivated).
2. **The pkg/board step's filter extends** `-run 'TestBoardSuite/TestGenerationUnhealthy'` → `-run 'TestBoardSuite/(TestGenerationUnhealthy|TestPin_QW)'` (the reviewer's exact form; the per-level unanchored `-run` semantics match all six `TestPin_QW_*` BoardSuite methods) — the generation-health arm keeps running, the quiet-wake battery joins by name. Step renamed to name the battery; `-v` added (the r1 rule's own evidence: every named family's tests must appear in the leg's output — a name-scoped filter that matched nothing would still print ok).
3. **A new PG-backed step runs the live-truth hub family** on the app package: `go test -timeout 600s -count=1 -v -run 'TestHubLiveAssignees' ./api/internal/app/` — untagged (the family's file is untagged; its PG-gating is the testharness's own skip discipline against THIS job's postgres service + migrations, which the job already provisions for the other steps). All three pins execute: the truth table, the degraded-consult UNKNOWN arm (the round-0 fix's regression pin), the unwired legs.
4. **The CHANGELOG [Unreleased] bullet** (the quiet-threshold-wake section) names every executed pin and the neither-had-an-executor truth.

First edit iteration tripped the #2411 lesson live: the step name's inner colon (`TestHubLiveAssignees:` — "mapping values are not allowed here", line 565) broke the YAML parse while HEAD parsed clean — caught by the pre-push `yaml.safe_load` gate, fixed by rephrasing to `TestHubLiveAssignees — …`, re-verified parse-clean.

## 2. The local gate (honest: selector-truth locally, execution arbitrates in CI)

- `python3 -c yaml.safe_load(ci.yml)` — **parses** (and HEAD's file verified parse-clean BEFORE my edit, isolating the break to my colon: the #2411 class reproduced and killed in the same leg).
- The six QW subtests verified to exist verbatim as BoardSuite methods (`grep 'func (s \*BoardSuite) TestPin_QW'` → QW-A/QW-B/QW-C/QW-D/QW-E/QW-F, `quiet_wake_integration_test.go` lines 132/187/213/237/273/296); the three hub pins verified in `board_live_source_test.go` (lines 31/112/170).
- `go test -tags integration -count=1 -run 'TestBoardSuite/(TestGenerationUnhealthy|TestPin_QW)' ./pkg/board/ -v` — compiles the tagged package green; the suite skips AT THE TOP on this PG-less sandbox (`--- SKIP: TestBoardSuite` — the suite's own pre-Run pgx ping skip), so subtest enumeration is CI's to show (the `-v` in the step makes the CI log self-evidencing).
- `go test -count=1 -v -run 'TestHubLiveAssignees' ./api/internal/app/` — the three pins SELECTED (=== RUN) and loud-SKIPped per-test through the testharness without a postgres — selector-truth proven locally for the hub family.
- No Go file touched; gofmt/vet/go build surfaces unchanged.

## 3. CI arbitration — the evidence, first-hand (the charter's verification bar CLOSED)

The push's synchronize event triggered ci.yml on `8d99d9617` (run **50628882476**). The Board-suite (PG) job — **156223030590**, name `Board suite (PG) — generation-health + renewal-retry + quiet-wake + live-truth pins + chaos chain` — **completed success**, and the job log's `-v` output names every pin at PASS:

- `--- PASS: TestBoardSuite/TestPin_QW_A_24hLeaseQuietHolderNudgedBornRed` (0.05s), `TestPin_QW_B_BusyAndUnknownQuietNeverWake` (0.05s), `TestPin_QW_C_LeaseDueRowBelongsToTheLadder` (0.35s), `TestPin_QW_D_ReWakeCadence` (0.05s), `TestPin_QW_E_SuspendedWorkspaceCandidatesSkipped` (0.04s), `TestPin_QW_F_DeliveryFailureReclaimsClaim` (0.05s) — the quiet-wake battery EXECUTED for the first time since #2335 narrowed the lane.
- The 8 `TestGenerationUnhealthy_*` subtests PASS (the pre-existing arm intact) and all 4 `TestPin_RP_*` subtests PASS — main's #2434 renewal-retry family, self-evidencing under the same union filter.
- The hub step: `--- PASS: TestHubLiveAssignees_TruthTable` (0.02s), `--- PASS: TestHubLiveAssignees_DegradedActiveConsultRendersUnknown` (0.01s — the round-0 robustness fix's own named regression pin, executing for the FIRST time anywhere), `--- PASS: TestHubLiveAssignees_UnwiredLegsDegradeToUnknown` (0.01s).

The test-integrity finding's fix-cost is closed exactly as prescribed: the Board-suite (PG) lane's filter extended + the PG-backed hub step added over the lane's postgres service + migrations, with the green evidence on the head. Never self-merge — the review lane owns the merge.

## 4. The ad49458ed re-rebase: the fleet landed the SAME wiring for its own pins mid-leg

While this fix sat on the branch, main advanced (3fe9ac2db → ad49458ed, PR #2434 — the #2420 class-2 liveness-renewal plane) and #2434 wired ITS renewal-retry pins into the SAME Board-suite (PG) lane by the SAME #2411 pattern: the job renamed to name renewal-retry, the pkg/board filter extended to `'TestBoardSuite/(TestGenerationUnhealthy|TestPin_RP_)'`, the same skip-silently hazard named in the comment. The lane convergence is independent confirmation of the fix's shape. The re-rebase resolved to the UNION, line-by-line:

- **ci.yml** — the job header carries all four families (`Board suite (PG) — generation-health + renewal-retry + quiet-wake + live-truth pins + chaos chain`); the comment block keeps main's RP paragraph AND this leg's executor-restoration paragraph; the pkg/board filter unions to `'TestBoardSuite/(TestGenerationUnhealthy|TestPin_RP_|TestPin_QW)'` with this leg's `-v` evidence rule (now self-evidencing main's RP family too); the hub step rides unchanged beside them.
- **pkg/board/ladder_metrics.go** — two conflicts: pick 1 = main's four renewal metric names + the lane's QuietWakesMetricName beside them; pick 2 = the round-1 revised QuietWakes prose (the re-diagnosis truth) over the stale pick-1 prose, main's names untouched. `gofmt` clean, `go build ./pkg/board/` green at each resolution.
- **CHANGELOG.md** — ONE `[Unreleased]`, both sections verbatim (main's renewal-retry entry keeps its landed position above the lane's quiet-wake section, the accepted 2034873c6 pattern), `>>>>>>>` markers gone (the leg-2 baked-marker class checked for explicitly).
- **worklogs** — main's #2434 took number 1458; the renumber bot renamed the lane's review-findings worklog 1458 → 1460 and this leg's sentinel → 1459 (the content references updated to 1460).
- Faithfulness: merge-base == origin/main tip `ad49458ed`; the tree diff vs the pre-rebase tip `99457bb1d` == EXACTLY main's 17-file delta + the two worklog renames (verified below); zero lane drift.

The scoped gate re-runs on the rebased head (now composing main's renewal-retry surface); CI's Board-suite (PG) job then arbitrates all THREE families (RP + QW + the hub pins) on the pushed head.
