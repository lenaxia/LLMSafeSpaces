# NNNN — the mustJSON cross-lane clash closure (tsk-mild-yoke-reviews)

**Date:** 2026-12-14 (defect + fix) / 2026-12-15 (closure verification)
**Task:** tsk-mild-yoke-reviews — "main CI lanes red post-merge: mustJSON redeclared across pkg/agent/opencode test files (cross-PR clash: #2318 new file x pre-existing port_lifecycle_integration_test.go)"
**Epic:** Live-observed platform defects 2026-12-13 (project platform-defects-1213)

## What broke

On merged main (PR #2312 merge commit 15953109b, head 696044d7c), the **Lint** and **Origin plugin freeze pin** jobs failed with a Go typecheck conflict: `mustJSON` declared in BOTH `pkg/agent/opencode/history_tool_input_matrix_test.go:236` (`func mustJSON(t *testing.T, v any) json.RawMessage`) and `pkg/agent/opencode/port_lifecycle_integration_test.go:132` (`func mustJSON(v any) []byte`). Check-run annotations: "mustJSON redeclared in this block", "not enough arguments in call to mustJSON", "other declaration of mustJSON (typecheck)". First failing runs: 49212089979 / 49212089191, started 2026-12-14T04:26Z. Default build, full test suite (race), coverage and all image builds stayed green — the duplicate only manifests outside the default build tags (the integration-tagged / broader typecheck lanes).

## Provenance of each declaration (the traceability record)

| Declaration | File:line | Signature | Introduced by |
|---|---|---|---|
| `mustJSON` (integration-tagged) | `pkg/agent/opencode/port_lifecycle_integration_test.go:132` | `func mustJSON(v any) []byte` | **PR #2234** — a40a1686c, "test(port): the five regression gates — route exhaustiveness, event parity, dual-stack isolation, live lifecycle, the 2.x contract script" |
| `mustJSON` (untagged) | `pkg/agent/opencode/history_tool_input_matrix_test.go:236` | `func mustJSON(t *testing.T, v any) json.RawMessage` | **PR #2318** — e528a6b30, "fix(frontend): opencode 2.4.5 tool-part input rendering — renamed input path key" |

Verified, not assumed (2026-12-15, on origin/main object store):

- `git cat-file -e 2ab4fbb8c:pkg/agent/opencode/port_lifecycle_integration_test.go` → EXISTS at the #2312 branch base (the helper pre-existed the clash).
- `git cat-file -e 2ab4fbb8c:pkg/agent/opencode/history_tool_input_matrix_test.go` → ABSENT at that base (the file arrived later via #2318).
- PR #2312 (15953109b) touched NEITHER file — its pkg/agent/opencode footprint is configwriter.go + 3 configwriter test files. The clash is a cross-PR merge integration break on main, not caused by #2312's diff (found by the tsk-cloven-loggia-thirsts worker during #2312 post-merge verification).

## The fix

**Commit 379e5a580** (2026-12-14T05:24:51Z, agentic-actor-coder[bot], release 0.44.44 golangci gate, direct to main): renamed the #2318 tool-input-matrix helper `mustJSON` → **`mustJSONMatrix`** (3 call sites + declaration, 8-line diff, one file). The port-lifecycle helper kept its name at fix time; it was LATER renamed `mustJSON` → **`mustJSONBytes`** by PR #2321 (b6d31d22b, board adoption). Note: `pkg/agent/opencode/wire/wire_v2_test.go:440` still declares `func mustJSON(t *testing.T, env EnvelopeV2) []byte` — package `wire`, a distinct Go package, so no clash with package `opencode` is possible. Net state on main today: ZERO bare `mustJSON` in package `opencode`; the two same-purpose helpers carry distinct names (`mustJSONMatrix`, `mustJSONBytes`).

## Closure verification (2026-12-15, origin/main @ 7c07f13f6)

Born-red reproduced first (the class pin):

- At the pre-fix tree c6e3ec675 (the 0.44.44 release cut, the exact tree the failing runs built): `go vet -tags integration ./pkg/agent/opencode/` → exit 1 with EXACTLY the three CI annotations — `port_lifecycle_integration_test.go:118:43: not enough arguments in call to mustJSON`, `port_lifecycle_integration_test.go:132:6: mustJSON redeclared in this block`, `history_tool_input_matrix_test.go:236:6: other declaration of mustJSON`.

Green on main tip (all local lanes, exit codes captured):

- `go build ./...` → 0
- `go vet ./...` → 0
- `go vet -tags integration ./pkg/agent/opencode/` → 0 (the lane that catches this class)
- `go test -tags integration -run '^$' -count=1 ./pkg/agent/opencode/` → 0 (integration-tagged tests compile)
- `go test -count=1 ./pkg/agent/opencode/` → ok 19.535s

CI on main (latest completed runs at closure):

- Run 49621248421 @ cc9403689 (2026-12-15T18:57Z): **Lint success**, **Origin plugin freeze pin success**, **SDK Integration (live API canaries) success** (38/38 jobs green).
- Run 49621248468 @ cc9403689: **Secrets Integration success**.

## The two annotation-free failures re-triaged

The original red window (49212089979 / 49212089191) also carried pkg/secrets integration and SDK Integration canary failures (exit 1, no mustJSON annotations). Disposition:

1. **pkg/secrets integration — independent root cause, NOT the mustJSON class.** Born-red #2311 test pin `TestBoardSuite/TestSubscriptions_ConsultResolvesEpicEdgesForTaskEvents` (subscriptions_integration_test.go:186, `Should not be: "project"`): the arm deleted edges BEFORE the consult and never deleted the task row, so its two assertions were mutually exclusive as written. Root-caused and fixed test-only by the #2307 surfaces lane as a Rule 5 drive-by ("the gate cannot pass with it present" — the mustJSON precedent, main tip 379e5a580); full write-up in worklog 1401 (§1). Green on main (49621248468).
2. **SDK Integration canaries — independent of mustJSON**, no shared root cause; green on main CI (job "SDK Integration (live API canaries)" in 49621248421).

Neither was re-filed as a separate defect: both were green on post-fix main, with the secrets root cause documented in worklog 1401.

## Class guard (so the cross-lane clash class stays dead)

The duplicate only manifests outside the default build tags. For any new `_test.go` in a package that already has integration-tagged files (or vice versa): run `go vet -tags integration ./pkg/<pkg>/` BEFORE push — `go vet ./...` alone does not compile integration-tagged files, so a same-name helper across a tagged and an untagged test file in one package ships green locally and reds the Lint / integration lanes. Related precedent: worklog 1401 §2 (the same lane renamed the port-lifecycle helper in its own branch to unblock the gate).
