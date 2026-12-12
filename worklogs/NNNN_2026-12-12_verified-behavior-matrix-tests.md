# Worklog NNNN — the verified-behavior matrix: tests for every class the 2026-12-12 live exercise checked (tsk-superb-rosemary-dines)

**Worker**: the matrix story's claim worker (platform session, claim b8f2f7c9…)
**Worktree**: /workspace/lls-adis-6 — branch `adis/matrix-tests` (from origin/main @ cc20af636, after all four dependency stories merged)
**Story**: tsk-superb-rosemary-dines — "Pin the verified-behavior matrix: tests for every scenario class the live exercise checked"
**Evidence pack**: /workspace/automation-exercise/REPORT.md §A/§B (the 2026-12-12 live exercise)

## The shape of the work

The exercise verified ~95 behaviors; most were already covered. The story asked for the
**inventory first** (class → existing test or GAP, carried in the PR description), then
**table-driven tests ONLY for the GAPs** — one test function per family, rows mapped 1:1
to the exercise's verified classes, no micro-test sprawl.

The inventory's headline: 18 of the 28 class-families were covered-existing (cited per
class in the PR description — dag_test.go's per-code pins, the wiring-guard V6/V7 matrix,
the gate parse/engine arms, the receiver's Dedup/skew/skip suites, scriptwrap's
python+node round-trips, the autodisable storm test's final tick, …). The 10 gap families
got one walk each across 6 new test files:

| Family (from REPORT.md) | The walk |
|---|---|
| run-input pointer violations (6 shapes) | `TestValidateRunInput_LiveExerciseViolationMatrix` — raw live-rendered message + typed location-only records, per shape |
| gate 5-case fail-closed matrix | `TestScheduler_RoutineGateFailClosedMatrix` — engine level, the EXACT named error in both audit surfaces, zero LLM legs |
| condition passthrough | `TestReconciler_ConditionPassthrough` — the node after a condition sees the pre-condition input, byte for byte |
| condition multi-case/missing-key | `TestWorkflowExecute_ConditionSemanticsMatrix` — first-match, second-match, all-false, missing-key, malformed-expr |
| http node output contract + dead host | `TestWorkflowExecute_HTTPNodeOutputContract` — {status, headers, body:str, duration_ms}, 404 surfaces, dial error in detail |
| receiver 401 codes + bidirectional skew | `TestWebhookReceiver_Auth401CodeAndSkewMatrix` — the three codes + both skew directions at HTTP level |
| secret rotation kills the old secret | `TestWebhookE2E_SecretRotationInvalidatesOldSecret` — e2e through the real create/rotate handlers and receiver |
| idempotency header + hash modes | `TestWebhookReceiver_IdempotencyModeMatrix` — default + custom header, dedup regardless of body; hash body+ts window; no second fire |
| mapped mode at the receiver | `TestWebhookReceiver_MappedModeRunInput` — the static doc IS the run input, envelope still audited |
| trigger mode/enum + mutual-exclusion validation | `TestTriggerValidation_Matrix` + `TestTriggerUpdate_MappedInputRevalidatesSchema` — create AND update arms |

## Decisions worth keeping

- **Covered-existing over rewriting.** The 13 spec-validation codes were already pinned
  per-code in `pkg/workflows/dag_test.go` (codes asserted); the family needed no second
  walk — the inventory cites the tests. Same for cron/tz, script-on-workflow-mode,
  targetWorkspaceId create-only, disarmed-at-boundary, closed-gate-no-LLM, open-gate
  vars, counter reset, already_running 409, and the YAML/specYaml surface.
- **Exact messages only where the exercise quoted them.** The six pointer-violation
  messages were verified verbatim live AND reproduce exactly through
  `santhosh-tekuri/jsonschema/v6` — so the walk pins the fragments. Elsewhere the pins
  assert typed records/status/dispatch counts (drift-resistant).
- **Red-where-meaningful, proven by mutation.** Five mutations (skew made
  one-directional; gate parse violation no longer fail-closed; passthrough broken; the
  http contract key renamed; the idempotency check deleted) each turned the matching walk
  red, each reverted to green. The full suite + race lane green on CI;
  `make fmt-check` green.
- **The one defect found is reported, not fixed** (per the story's scope rule):
  `trigger_create` accepts `autoDisableAfter < 1` (0 stores; the first failure disables
  instantly) while the update path rejects it with `auto_disable_after must be >= 1`
  (triggers.go:1148 has no create-side twin at ~719). Filed to the manager in the PR
  description's finding section — a validation asymmetry, not a test patch.

## Verification

- `go test ./pkg/... ./api/...` green; the agentd package's only failures are the
  documented pod-env-sensitive `TestPiRefreshEnv*` / `TestSupervisePiSubprocess*` (green
  on CI's clean runners; verified identical without this branch's files).
- CI on PR #2300: Test (-short, with coverage) ✅, Test (full suite, race detector) ✅,
  Lint ✅, review APPROVED (one style finding — this worklog — remediated in the
  follow-up commit). govulncheck red is the pre-existing GO-2026-7052 (x/net) main
  branch issue (tsk-tinted-wasabi-drills), failing every PR in the train identically.
