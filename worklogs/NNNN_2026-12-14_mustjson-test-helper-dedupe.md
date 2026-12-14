# Worklog: The mustJSON test-helper cross-PR merge clash on pkg/agent/opencode — provenance, the two renames that deduped it, and the post-fix lane verification

**Date:** 2026-12-14
**Session:** tsk-mild-yoke-reviews (board: platform-defects-1213, epic: live-observed platform defects 2026-12-13)
**Status:** Complete — dedupe verified on main, lanes green, the two annotation-free canary failures re-filed (tsk-wayward-whistle-sweeps, tsk-sappy-council-endures)

---

## Objective

Main's merge pipeline went red after the 2026-12-14 04:26Z window: the **Lint** and **Origin plugin freeze pin** jobs failed with a Go typecheck conflict — `mustJSON` declared in BOTH `pkg/agent/opencode/history_tool_input_matrix_test.go:236` (`func mustJSON(t *testing.T, v any) json.RawMessage`) and `pkg/agent/opencode/port_lifecycle_integration_test.go:132` (`func mustJSON(v any) []byte`). Check-run annotations: "mustJSON redeclared in this block", "not enough arguments in call to mustJSON", "other declaration of mustJSON (typecheck)". Deliverables: verify the dedupe holds with both call sites compiling, prove the clash's provenance (which PR introduced which declaration) so the cross-lane clash class stays traceable, and re-triage the two annotation-free failures riding the same run window (pkg/secrets integration, SDK Integration canaries).

This story was opened by the tsk-cloven-loggia-thirsts worker's post-merge verification of PR #2312; PR #2312 itself is merged, APPROVED, and unaffected (its pkg/agent/opencode footprint is configwriter.go + 3 configwriter test files only).

## Provenance of each declaration (the traceability record)

The clash is a cross-PR merge integration break: two sibling lanes each introduced a same-named package-level test helper into `pkg/agent/opencode` (one Go package = one declaration namespace for test files).

| Declaration | Introduced by | PR | When (UTC) | Line at clash time |
|---|---|---|---|---|
| `func mustJSON(v any) []byte` in `pkg/agent/opencode/port_lifecycle_integration_test.go` | `a40a1686c` "test(port): the five regression gates — route exhaustiveness, event parity, dual-stack isolation, live lifecycle, the 2.x contract script" (author: opencode agent superb-oxbow-mows) | **#2234** | 2026-12-08 01:35 | :132 |
| `func mustJSON(t *testing.T, v any) json.RawMessage` in `pkg/agent/opencode/history_tool_input_matrix_test.go` | `e528a6b30` "fix(frontend): opencode 2.4.5 tool-part input rendering — renamed input path key" | **#2318** | 2026-12-14 03:55 | :236 |

- Neither declaration was touched by PR #2312 (merge commit `15953109b`, head `696044d7c`, merged 04:24Z) — `port_lifecycle_integration_test.go` pre-existed at #2312's branch base (`2ab4fbb8c`). #2312's merge merely triggered the first CI run that compiled BOTH files into one package's test binary.
- First failing runs: **49212089979** (CI workflow, Lint + Origin plugin freeze pin red, every other job green) and **49212089191** (Secrets Integration workflow), both started 04:26Z. The clash bites only the lanes that compile outside the default build tags / with broader scope (golangci typecheck + the integration-tag build); the default build, the full race suite, coverage, and all image builds stayed green because the duplicate lives in test files and the integration-tagged file is excluded from the default test build.

## The dedupe (two renames, both call-site sets compiling)

**Fix A — `379e5a580`** (2026-12-14 05:24:51Z, direct push to main by agentic-actor-coder[bot], unblocking the release-0.44.44 golangci gate; no PR):
`history_tool_input_matrix_test.go`'s helper renamed `mustJSON` → **`mustJSONMatrix`** — 4 renamed lines total: the declaration + its 3 call sites (`collectV1WireTools` ×2 at :75/:82, `collectV2WireTools` ×1 at :121). One `mustJSON` remains in the package after this fix (port_lifecycle's), which is legal — the conflict is gone.

**Fix B — `395149bf5`** (2026-12-14 06:02:56Z, a commit carried inside PR #2321's branch, landed on main via the `b6d31d22b` squash-merge at 06:08Z — "#2321 feat(board): adoption — the orphan-only retarget verb"):
`port_lifecycle_integration_test.go`'s legacy helper renamed `mustJSON` → **`mustJSONBytes`** (the declaration + its 1 call site in the SSE-chunk writer). The #2321 worker hit the same collision on their branch while main still carried the pre-Fix-A state and resolved their side. Belt-and-braces: after both fixes the package carries NO `mustJSON` at all.

**Post-fix state (main @ `78f9a8217`):** the only `mustJSON` left under `pkg/agent/opencode/` is `pkg/agent/opencode/wire/wire_v2_test.go:440` — a DIFFERENT Go package (`pkg/agent/opencode/wire`), no clash possible in that subtree. The rest of the repo carries four more same-named test helpers, each in its own Go package and none in this clash's scope: `api/internal/services/database/imagefactory_test.go:41`, `api/internal/services/policy/service_test.go:38`, `cmd/workspace-agentd/sessionstate_wiring_test.go:129`, `pkg/workflows/dag_test.go:9` (repo-wide `func mustJSON(` = 5 declarations, all in distinct packages). The dedupe achieved the charter's goal by rename (no shared-helper file needed): both call-site sets compile, and a third same-named helper in the package would now be caught by the same typecheck the two fixes cleared.

## Verification (criterion 1: compiles + vet + the integration-tag lanes)

Local, at main `78f9a8217` (go1.26.11):

- `go build ./...` — green.
- `go vet ./...` — green.
- `go vet -tags integration ./pkg/agent/opencode/` — green (this is the lane class where the duplicate manifested: the integration build tag pulls `port_lifecycle_integration_test.go` into the package's test compile).
- `go test -tags integration -run xxx -count=1 ./pkg/agent/opencode/` — test binary compiles (ok, no tests run).

CI, post-fix:

- Run **49219275659** @ `379e5a580` (05:25Z): overall success — the Lint job's mustJSON typecheck conflict GONE (the job had been red since 04:24Z on this exact class; the pre-fix red run 49212111126 @ `77e829fc1` shows Lint + Origin pin failed with the mustJSON annotations).
- Run **49248285986** @ `78f9a8217` (08:52Z, current main): **Lint success**, **Origin plugin freeze pin success**. The only post-fix Lint red anywhere on main is run 49245579142 @ `0ce710c04` (08:35Z) — a repolint worklog-numbering check, fixed by `50ac2b90d` ("chore(repolint): assign worklog numbers"), unrelated to typecheck.

## Re-triage of the two annotation-free failures (criterion 2)

Both rode the same 04:26Z run window, both are exit-1-with-no-mustJSON-annotation, and both are INDEPENDENT of the clash — re-filed as their own stories with their own root causes:

**1. `tsk-wayward-whistle-sweeps` — SDK Integration (live API canaries): the mcp-tools canary's `tools/list` response exceeds the canary client's 64KB `bufio.Scanner` cap.** Red on every main SDK job since 2026-12-13 (first red job 150927727717 @ run 49064131709, commit `17110c06c`; last green @ `5d2a1dda6`), persisting before AND after the mustJSON fix (job 151533538969 on the post-fix green run 49248285986). Symptom: `FAIL tools/list: no error: EOF reading response`, 0 passed / 1 failed, everything else green with the same binary. Root cause PROVEN by local measurement: the canary's `newStdioClient` uses `bufio.Scanner` defaults (65,536-byte max token) and mislabels any `Scan()==false` as EOF — the MCP server's tools/list response is a single JSON line measuring **69,664 bytes / 71 tools** at main (measured by spawning the built binary with a 1MB scanner buffer), vs **65,263 bytes / 70 tools** at the last-green commit — 273 bytes under the cap. `17110c06c` (#2302's `workflowDeleted` signal) crossed the line. Note: the CI workflow conclusion masks this job (continue-on-error) — run 49239309804 reads "success" with the SDK job failed. Fix direction + acceptance criteria in the story.

**2. `tsk-sappy-council-endures` — pkg/secrets integration: `TestPin_S8_3_LiveClaimNeverAborted/"nudged-but-undecided"` is timing-flaky.** Latest failure run **49248286005** @ `78f9a8217` (08:52Z): `reclaim_abort_pins_test.go:333` expected `nudger.count()==1`, got 2 — on Go code byte-identical to the green run an hour earlier (`0ce710c04` @ 08:35Z; the commits between are CHANGELOG/chart/repolint only). Mechanism (code-verified): the pin counts nudges DB-WIDE (`fakeNudger` receives every delivery; the reconciler has exactly ONE delivery call site, `deliverLadderNudges` at reconciler.go:2907, and the victim scan selects every lapsed in_progress row in the database), while the BoardSuite truncates tables only at suite boundaries — leftover in_progress rows from earlier tests lapse into nudge-eligibility as wall-clock advances and inflate the count. The lane's two earlier red classes in the same window (the #2311 born-red subscription-consult pin, fixed by `e33620b6d`; the #2328 `app.go:2050` `:=` merge residue, fixed by `822112fc8`) are recorded in the story so the lane's failure history stays one document. Fix direction + acceptance criteria in the story.

## Key decisions

- **Dedupe by rename, not shared file.** The two helpers have DIFFERENT signatures and semantics (`mustJSONMatrix(t, v) json.RawMessage` with require.NoError vs `mustJSONBytes(v) []byte` with fail-soft `{}`) — a shared helper would have forced one contract onto both call-site families. The renames keep each family's contract, and the names now say what they do (matrix/bytes), which also makes a future third collision self-explanatory in review.
- **Verification breadth matches the failure surface.** The duplicate only manifests outside the default build tags, so the verification explicitly covers the integration-tag vet and test compile (`-tags integration`), not just the default build — the charter's stated trap.
- **Re-file, don't absorb.** Both canary failures have root causes in OTHER lanes' code (the canary client, the board test harness) with their own fix shapes and review norms; re-filing with proven root causes keeps this story's diff at zero Go-code churn (this worklog is its only payload) and gives each lane an actionable, evidenced charter.

## Blockers

None.
