# Worklog: SDK canary mcp-tools red since 12-13 — the 64KB scanner cap silently crossed by tools/list schema growth

**Date:** 2026-12-14
**Session:** Fix the canary-CLIENT bufio cap + mislabeled EOF (tsk-wayward-whistle-sweeps, project platform-defects-1213)
**Status:** Complete (pending CI verification on main)

---

## Objective

Every main-run **SDK Integration (live API canaries)** job has been red since 2026-12-13 with exactly one failing check: `=== Canary: mcp-server / mcp-tools ===` → `FAIL tools/list: no error: EOF reading response` → `0 passed, 1 failed` (all other canaries pass with the same binary). The server is healthy; find and fix the real cause and make the failure class structurally traceable.

## Work Completed

### Root cause (measured, not inferred)

`sdks/canary/mcp/main.go` `newStdioClient` built `bufio.NewScanner(stdout)` with the DEFAULT 64KB max token size (`bufio.MaxScanTokenSize` = 65,536), and `sendWithTimeout` treated ANY `Scan()==false` as EOF:

```go
if !c.stdout.Scan() {
    return nil, fmt.Errorf("EOF reading response")
}
```

`bufio.Scanner` returns false on BOTH true EOF and `bufio.ErrTooLong` — the error was swallowed and mislabeled. The MCP `tools/list` response is a single JSON line whose size grows with tool-registry schemas, and it crossed the cap:

- **@ 5d2a1dda6** (2026-12-12 20:14, last green SDK job, run 49021036156): **65,263 bytes / 70 tools** — 273 bytes UNDER the cap. The payload was riding the edge.
- **@ 17110c06c** (2026-12-13, PR #2302 — trigger_list's `workflowDeleted` dangling-workflow signal, +10 lines in pkg/mcp/workflow_tools.go): **65,891 bytes** — 355 bytes OVER the cap. This is the crossing commit; job 150927727717 (run 49064131709, 2026-12-13 03:57Z) is the first red.
- **@ 78f9a8217** (main at triage, 2026-12-14): **69,664 bytes / 71 tools** — 4,128 bytes over; board-tool schema growth (#2307 surfaces etc.) widened the gap.
- `initialize` (168 bytes) always fits, which is why the client constructor succeeds and the failure surfaces exactly at tools/list.

All four numbers above were measured in THIS session via the documented spawn procedure (below); the 5d2a1dda6 and 78f9a8217 values reproduce the triage numbers byte-for-byte.

### The documented local spawn measurement procedure

From the repo root, at any commit (use a throwaway `git worktree add /tmp/prov-<sha> <sha>` to avoid disturbing lanes):

```sh
git worktree add /tmp/prov-<sha> <sha> -f
cd /tmp/prov-<sha> && go build -o /tmp/prov-<sha>-mcp ./cmd/mcp/
go run /tmp/measure_toolslist.go /tmp/prov-<sha>-mcp   # harness: spawn over stdio,
                                                       # initialize + tools/list,
                                                       # read with a 1MB-buffer scanner,
                                                       # print the exact line size
```

The harness (`measure_toolslist.go`) spawns the binary with `LLMSAFESPACES_URL` + placeholder `LLMSAFESPACES_API_KEY` (the server dials the API lazily, so tools/list is served from the in-process registry — no live backend needed), writes `initialize` then `tools/list` as JSON lines, and reads each response with `bufio.Scanner` raised to 1MB, printing `len(line)` per response. Expected: `initialize: 168 bytes` then `tools/list: <N> bytes`.

### The fix — sdks/canary/mcp/main.go (canary client, NOT the server)

1. **Buffer raise:** new `responseScanBufferMax = 1 << 20` constant; `c.stdout.Buffer(make([]byte, responseScanBufferMax), responseScanBufferMax)` applied in `newStdioClient` immediately after scanner construction, BEFORE the first `send` (initialize). ~14x headroom over the measured 69,664B payload.
2. **Honest error path:** in `sendWithTimeout`, `Scan()==false` now distinguishes the two cases — `c.stdout.Err()` is surfaced (`read response to <method>: <scanner error>`) when a scanner error occurred; only a genuine clean stream end reports `EOF reading response to <method>`. Proven locally: with the buffer artificially shrunk to 64 bytes the client reports `initialize: read response to initialize: bufio.Scanner: token too long` instead of a fake EOF.

### A/B proof, same binary

Against the locally built `./cmd/mcp/mcp` from this branch's tree:

- PRE-FIX client (built from main bf99a51da): `FAIL tools/list: no error: EOF reading response` → `0 passed, 1 failed` — CI's failure reproduced verbatim, offline.
- FIXED client (this branch): `PASS tools/list: no error` + all description/schema contract checks → mcp-tools scenario green.

### The schema-growth guard LANDED (AC3 — decision: pin, not decline)

New `pkg/repolint/canary_mcp_tools_parity_test.go::TestCanary_MCPToolsList_PayloadBudget`: builds the REAL registry in-process (same setup as the existing `TestCanary_MCPTools_Parity`), marshals the `tools/list` result exactly as the server transports it, and requires the payload under `mcpToolsListPayloadBudget = 512KB` (half the canary's 1MB scanner buffer). Measured in this session: **69,630 bytes / 71 tools** (the 34-byte delta vs the 69,664B wire figure is the JSON-RPC envelope the harness measures). On failure the message names the budget, the canary buffer, and requires raising both together, deliberately. A t.Logf records the payload size in every CI run, so schema growth is now a visible trend line, not a silent cap crossing.

### CI visibility note (for the next triager)

The workflow-level conclusion HIDES this failure: `sdk-canary` runs with `continue-on-error: true` (comment cites the kind-cluster workspace scenarios), so a red mcp-tools check shows as a green workflow "success" (e.g. run 49239309804). Always check the JOB level (job name `SDK Integration (live API canaries)`), not the run level. Red job IDs 2026-12-13→14: 150927727717 (first), 151178697412, 151380771525, 151423291684, 151438617177, 151492832171, 151533538969.

### Review round 0 response (PR #2337, verdict: request-changes — two findings, both addressed)

1. **test-integrity (rule:0) — the new Scan()==false classification had no automated test.** Fixed: `TestSendWithTimeout_ErrTooLongNotEOF` + `TestSendWithTimeout_TrueEOFNamesMethod` in `sdks/canary/mcp/tools_test.go` (package main). The first builds `stdioClient{stdin: nopWriteCloser{io.Discard}, stdout: bufio.NewScanner(strings.NewReader(65537-byte line))}` with the DEFAULT 64KB cap — the exact shape the server's tools/list grew into on 12-13 — and asserts the error wraps `token too long`, names the method (`read response to tools/list`), and contains NO "EOF"; the second feeds a clean stream end and asserts the truthful `EOF reading response to tools/list` wording with no scanner-error claim. A refactor of `sendWithTimeout` can no longer silently reintroduce the mislabeled EOF.
2. **security (rule:5) — govulncheck red on the reviewed head (pre-existing, diff-independent).** Fixed in this PR rather than left red: `golang.org/x/net v0.62.0 → v0.64.0` (GO-2026-7052/GO-2026-7051 CPU-exhaustion fixes; x/term → v0.48.0, x/text → v0.44.0 transitively) in the root module, and `.github/workflows/security-scan.yml` govulncheck `go-version: 1.26.11 → 1.26.12` (the stdlib fix for GO-2026-7052). Note: the sandbox toolchain is 1.26.6, so a LOCAL govulncheck cannot prove green (it would flag the old stdlib regardless) — the CI govulncheck job on 1.26.12 is the regression instrument, as the reviewer specified.

The SDK canary itself was already GREEN on the round-0 head (PR run 49279066380, job 151628503946: `PASS tools/list: no error`, mcp-tools green; review verified the payload-budget measurement and the worklog claims against the code).

## Key Decisions

- **Fix the canary client, not the server.** The server binary is healthy (every other canary passes with the same binary; auth-neg/cred-and-input-neg green on the same runs). Shrinking server payloads to fit a client's default buffer would be the wrong direction — the client must tolerate realistic payload growth.
- **1MB buffer, not a "just-over-current-size" bump.** The payload went from 65,263B to 69,664B in one day of schema work; a 70KB buffer would re-cross within days. 1MB gives ~14x headroom while remaining trivial memory.
- **Land the payload-size pin rather than decline it.** The task marked it optional, but the class — schema growth silently re-crossing a fixed client buffer — already caused a day of mislabeled-EOF reds and only got diagnosed via manual measurement. A green-path repolint test is the cheapest structural guard; it fires at half the buffer, well before any client cap is at risk.
- **Keep "EOF" wording for true EOF** (with the method named) so the message stays truthful for genuine stream ends; scanner errors get their own wrapping. The failure-mode text people grep for (`EOF reading response`) remains findable but can no longer mask `ErrTooLong`.

## Blockers

None.

## Tests Run

- `cd sdks/canary/mcp && go build ./... && go vet ./...` — PASS
- `cd sdks/canary/mcp && go test ./... -count=1` — PASS (tool-contract unit tests)
- `cd sdks/canary/mcp && go test ./... -run 'TestSendWithTimeout' -v -count=1` — PASS (both error-classification tests, review round 0)
- `cd llmsafespaces && go build ./...` — PASS on the round-1 head (x/net v0.64.0)
- `gofmt -l sdks/canary/mcp/ pkg/repolint/` — clean
- `go vet ./pkg/repolint/` — PASS
- `go test ./pkg/repolint/ -run 'TestCanary_MCPTools' -v -count=1` — PASS; `TestCanary_MCPToolsList_PayloadBudget` logs `tools/list payload: 69630 bytes, 71 tools (budget 524288, canary scanner buffer 1MB)`
- Spawn measurement (procedure above): 65,263B @ 5d2a1dda6, 65,891B @ 17110c06c, 69,664B @ 78f9a8217 and @ this branch head — all as recorded
- Local A/B canary run (pre-fix vs fixed client, same binary) — FAIL/PASS as recorded above

## Next Steps

- Push branch, open PR; verify the PR's `SDK Integration (live API canaries)` JOB is green (mcp-tools check passing), then merge; verify the post-fix MAIN run's SDK job green and record the URL in the task/board evidence (AC1).
- Watchers of the class: if `TestCanary_MCPToolsList_PayloadBudget` ever fails, raise `mcpToolsListPayloadBudget` AND `responseScanBufferMax` together in one change.

## Files Modified

- `sdks/canary/mcp/main.go` — `responseScanBufferMax` const; scanner buffer raise in `newStdioClient`; honest scanner-error path in `sendWithTimeout`
- `sdks/canary/mcp/tools_test.go` — `nopWriteCloser` + the two `TestSendWithTimeout_*` error-classification tests (review round 0)
- `pkg/repolint/canary_mcp_tools_parity_test.go` — `mcpToolsListPayloadBudget` const + `TestCanary_MCPToolsList_PayloadBudget`
- `go.mod` / `go.sum` — x/net v0.64.0 (+x/term, x/text transitives) for the GO-2026-7052/GO-2026-7051 fixes (review round 0)
- `.github/workflows/security-scan.yml` — govulncheck go-version 1.26.12 (stdlib fix) (review round 0)
- `worklogs/1406_2026-12-14_canary-mcp-tools-scanner-buffer.md` — this entry

## Post-merge re-verification (2026-12-15, claim refresh after lease-lapse reclaim)

The task's in_review claim lapsed at 2026-12-15T21:46:51Z and was re-claimed (worker valiant-bunker-triumphs); no new code work — this section records the fresh AC re-verification against live main, one day post-merge, so the evidence stays current at review time.

- **AC1 holds on live main.** Every post-fix main run where the `SDK Integration (live API canaries)` job actually RAN is green — checked run-by-run on 2026-12-15: 49453696001, 49478768793, 49479059007, 49491668051, 49491765550, and most recently 49621248421 @ cc9403689 (job 152831232905: `=== Canary: mcp-server / mcp-tools ===` → `PASS tools/list: no error`).
- **AC3 holds — no budget re-cross.** `go test ./pkg/repolint/ -run TestCanary_MCPToolsList_PayloadBudget -v -count=1` → PASS, `tools/list payload: 69630 bytes, 71 tools (budget 524288, canary scanner buffer 1MB)` — the payload is unchanged post-merge (69,630 bytes vs the 69,664B raw-line measurement; the pin marshals in-process, hence the small delta) and sits at ~13% of the 512KB budget; the pin is green in CI's `Test (full suite, race detector)` (job 152817036640 @ run 49621248421). Local `go build ./...` + `go vet ./...` + `go test ./...` green in sdks/canary/mcp.
- **Visibility note for a fresh job-level check (the 12-13 lesson, recurring shape).** The newest main CI run at re-verification time — 49645494131 @ 7c07f13f6 — is RED, but at `Test (-short, with coverage)` (`TestRelayRearm_NoStackBehindDeferredKill`, cmd/workspace-agentd — a defect OUTSIDE this task's scope, filed separately); the `SDK Integration (live API canaries)` job on that run was SKIPPED downstream of that failure, NOT red. A newest-run glance must not read the skip as a regression of this fix: the most recent run where the SDK job executed (49621248421) is green on every canary. Also note the docs-only main head 8b7e5bcf3 has no CI run row at all (docs-only path filter) — the `Detect zero-run PR heads` watchdog covers that class.
- **AC2 unchanged** — the three measurements and the spawn procedure above remain the provenance record; nothing re-measured differently.

### Tests Run (re-verification, 2026-12-15)

- `gh run view <id> --json jobs` sweep over the last 8 main CI runs — `SDK Integration (live API canaries)` green on every run where it executed; skipped-only on 49645494131 (upstream unrelated red)
- `gh api .../actions/jobs/152831232905/logs` — `PASS tools/list: no error` for the mcp-tools canary
- `gh api .../actions/jobs/152817036640/logs` — `Test (full suite, race detector)` success (payload-budget pin green in CI)
- `cd sdks/canary/mcp && go build ./... && go vet ./... && go test ./...` — PASS
- `go test ./pkg/repolint/ -run TestCanary_MCPToolsList_PayloadBudget -v -count=1` — PASS
