# Worklog: the govuln x/net bump — GO-2026-7052/7051 cleared at module level; lane GREEN on the PR head (go1.26.12 scan pin via #2337); the shipped-binary toolchain follow-up stays scoped (tsk-inky-almanac-rambles)

**Worker**: pi agent (task tsk-inky-almanac-rambles, claim 6f07e68e-dd0e-4feb-bc0e-346930b3fb05)
**Worktree**: /workspace/wt-govuln-bump — branch `chore/govuln-x-net-bump` (from origin/main @ bf99a51da; origin/main verified unchanged through the session)
**Story**: the 2026-12-14 fleet-wide govulncheck RED (GO-2026-7052 + 7051 + 7049, plus stdlib net/http and mime/multipart findings on go1.26.11, x/net@v0.62.0) — the gate paints every worker PR red and forced three documented adjudication overrides this incident.
**Status**: Complete — deliverable 1 delivered (and independently converged by main mid-session — see Round 2); deliverable 2 delivered with an empirical matrix; **deliverable 3 achieved on the PR head's CI run** (the lane went green when main's #2337 moved the scan pin to go1.26.12 — see Round 2); the build-image half of the stdlib story remains scoped to the follow-up; PR #2344 MERGED (squash `f7f1bc7fb`) — see Round 4 for the post-merge citation-truth repair + the duplicate-header guard.

## Objective

1. Bump `golang.org/x/net` to ≥ v0.64.0 (go.mod/go.sum, `go mod tidy`, no API breakage, full test suite green).
2. Assess the stdlib net/http findings: does the pinned toolchain resolve them; if a bump is required, scope the follow-up (this story does NOT bump the toolchain).
3. Verify govulncheck goes GREEN in CI on the PR.

## Work Completed

**The bump (deliverable 1)** — `go get golang.org/x/net@v0.64.0` + `go mod tidy` (tidy clean):

- `golang.org/x/net` v0.62.0 → **v0.64.0** — the DB's exact "Fixed in" version for GO-2026-7052/7051. v0.65.0 exists on the proxy; the minimal fix version is the smallest honest diff and what the story pins (">= v0.64.0") — Renovate owns forward pins on its own cadence.
- The sibling x/ modules x/net v0.64.0 requires moved with it: crypto 0.58.0→0.60.0, sync 0.24.0→0.25.0, sys 0.49.0→0.50.0, term 0.47.0→0.48.0, text 0.43.0→0.44.0, mod 0.41.0→0.42.0, tools 0.51.0→0.52.0.
- Diff is go.mod + go.sum ONLY (16 + 32 lines, all version pins) — zero production code, exactly the acceptance criterion's allowed surface.
- `go build ./...` exit 0 — no API breakage.
- Full suite in CI's canonical form (`go test -timeout 1500s -race -count=1 ./...`, ci.yml:501): **all 128 packages green except cmd/workspace-agentd's documented pre-existing environmental set** — every failure classified, see below. The heavy packages passed clean under -race (api/internal/handlers 381.7s, api/internal/app 55.2s, api/internal/server, controller, pkg/board, pkg/agentd, pkg/agent trees all ok).

**The full-suite failure classification (born-environmental, reproduced on the pristine base):**

cmd/workspace-agentd failed with 9 tests. Each was classified, none introduced by the bump:

- `TestSupervisePiSubprocess_GracefulShutdown` + `TestSupervisePiSubprocess_RepeatSignalExitsAtOnce` (60s signal-timing) — the TWO documented known-unrelated sandbox-signal failures (COORDINATE rows #2252-extract/#2252-pi/#2261, repeatedly reproduced on clean bases).
- The six runner-env family (`TestPiRefreshEnv_{AppliesDeltaToChildEnv,EmptyDeltaIsRevocation,FailureKeepsLastGoodAndDegrades,PasswordKeyExcludedFromDerivedRev}`, `TestPiSupervisor_SetSpawnEnvStores`, `TestPiChildCmd_ParentWinsOnDeltaConflict`, pi_spawn_env_2245_test.go) — this sandbox's ambient GH_TOKEN (and sibling env) rides parent-wins into the child env. Mechanism verified: `env -u GH_TOKEN` → 5/6 pass, exactly the documented count; the residual (`TestPiRefreshEnv_AppliesDeltaToChildEnv`) **reproduced byte-identically on pristine origin/main @ bf99a51da in an isolated worktree (/tmp/base-govuln, `env -u GH_TOKEN`) — FAIL, 0.059s** — so the class is base-carried, not bump-carried.
- `TestControlSocketHarnessParityGate` — the disk_recover read hit its i/o deadline under concurrent-worker load (another lane's -race suite was grinding on this pod during the run — the exact "2-CPU load contamination" shape #2261's lane documented: "parity gate PASSES alone"). Verified: re-run alone on the PR head — **ok 23.5s under -race**.

**The stdlib assessment (deliverable 2)** — the empirical govulncheck matrix (scanner govulncheck@v1.11.0, DB updated 2026-12-11; go1.26.11 toolchain unless noted):

| # | Tree | Toolchain | Result | Exit |
|---|------|-----------|--------|------|
| 1 | origin/main @ bf99a51da (x/net v0.62.0) | go1.26.11 | 5 CALLED stdlib findings (GO-2026-7052, 7051, 7049, 7039, 7037 — traces into pre-existing api/ + controller/ code: board_worker_comms, proxy_contract_stream, workflows/engine, uploads, turnstile, dev_preview) + the GO-2026-7052/7051 x/net@v0.62.0 module sections (shown with traces, counted uncalled) | 3 |
| 2 | this branch (x/net v0.64.0) | go1.26.11 | the SAME 5 stdlib findings; the x/net module sections of 7052/7051 GONE; 1 pre-existing UNCALLED module finding remains (GO-2026-6911, mcp-go — see below) | 3 |
| 3 | this branch | **go1.26.12** (simulated: GOTOOLCHAIN=go1.26.12) | "Your code is affected by 0 vulnerabilities" | **0** |

Assessment, with evidence:

- The five exit-3 drivers are ALL standard-library findings: net/http@go1.26.11 (GO-2026-7052 ReverseProxy trailers, 7051 IDNA CPU, 7049 HTTPS-proxy HTTP/2 pooling, 7037 media-type allocations) and mime/multipart@go1.26.11 (GO-2026-7039 Content-Disposition pinning). The DB's fix version for every one: **go1.26.12 — already released** (`golang.org/toolchain@v0.0.1-go1.26.12.linux-amd64` is on proxy.golang.org).
- **The pinned toolchains do NOT resolve them.** go.mod pins `go 1.26.11`; the CI scan lane pins `go-version: "1.26.11"` (security-scan.yml:80); the build images (`api/Dockerfile`, `controller/Dockerfile`) pin the `golang:1.26@sha256:5c3f3f28…` digest whose base is **go1.26.10** (verified from the registry config blob: `GOLANG_VERSION=1.26.10`, created 2026-10-20, `GOTOOLCHAIN=local`). BUT both builders set `ENV GOTOOLCHAIN=auto`, so the image's base Go never compiles anything — the EFFECTIVE build toolchain is whatever go.mod's directive demands (today 1.26.11). Neither 1.26.10 nor 1.26.11 contains the fix, so the shipped binaries are built with a vulnerable stdlib until the directive moves.
- **The follow-up is fully scoped and precedent-exact**: the 2026-11-15 incident (GO-2026-6859 — the same stdlib class) was cleared by TWO commits — `01fbe2d50` (go.mod `go 1.26.10`→`1.26.11`, one line) + `cea869e09` (15 workflow files, 22 `go-version` pin lines → 1.26.11; "(CI GOTOOLCHAIN=local)" — the runner pins must move too: the go.mod-only push did NOT clear the lane, the 22-line pin commit 12 minutes later did). The 1.26.12 shape: go.mod `go 1.26.12` + the same 22 pin lines → 1.26.12; matrix row 3 proves the scan then exits 0. Optional hygiene in the same follow-up: bump the two Dockerfile digests to a 1.26.12-base image (not required for correctness — GOTOOLCHAIN=auto makes the directive rule).
- **Observed, out of scope**: one UNCALLED module finding remains post-bump — GO-2026-6911 in `github.com/mark3labs/mcp-go@v0.54.0` (SSRF/credential leak via unvalidated redirects and SSE endpoint origin; fixed in v1.5.1-0.20261109144041 — a MAJOR-version jump of mcp-go, its own story). It does not drive the exit code ("your code doesn't appear to call these vulnerabilities") — recorded so it isn't rediscovered as a surprise.

**The lane-green criterion (deliverable 3) — why it cannot be met by THIS story:**

- The x/net bump cleared every finding it could (matrix rows 1→2: the module-level GO-2026-7052/7051 entries vanished). The scan still exits 3 — solely on the five stdlib findings.
- Clearing them requires the effective toolchain ≥ 1.26.12. The story's constraint ("this story does NOT bump the toolchain") and the acceptance diff ("go.mod/go.sum + worklog/changelog/coordinate") exclude BOTH levers: the go.mod `go` directive IS a toolchain pin, and the workflow pins are outside the allowed diff. The Nov 15 precedent confirms the lane tracks the toolchain pins, not the dependency graph.
- Therefore the PR head CANNOT carry a green govulncheck lane; the honest state is: **the lane's remaining red is stdlib-only — zero findings attributable to the dependency graph — and the one-line-class follow-up (go.mod directive + 22 workflow pins, the 01fbe2d50+cea869e09 shape) is fully scoped with the exit-0 simulation as proof.** The adjudication-override burden stays until that follow-up merges, but the remaining red is now precisely bounded to one commit-class, not a dependency drift.

## Key Decisions

- **v0.64.0, not v0.65.0**: the story pins ">= v0.64.0"; the minimal fix version is the smallest honest diff and matches the DB's "Fixed in" for the named advisories.
- **No toolchain change anywhere**: per the story. The assessment documents that neither the CI pins (1.26.11), the build-image digest base (1.26.10 — moot under GOTOOLCHAIN=auto; effective = go.mod's directive), nor go.mod (1.26.11) resolves the stdlib findings.
- **mcp-go GO-2026-6911 left alone**: uncalled (informational only), the fix is a major-version jump — recorded, not chased.
- **Full suite run chunked**: the pod hosts multiple concurrent worker sessions and long single commands get killed by infrastructure interrupts; the suite was therefore run in six chunks covering all 128 packages with identical flags (`-race -count=1 -timeout 1500s`) — coverage verified by set-difference (`comm` of go list ./... vs results), zero uncovered.

## Evidence

- `go get golang.org/x/net@v0.64.0 && go mod tidy` — clean; `git diff --stat`: go.mod 16 lines, go.sum 32 lines, version pins only; `go list -m golang.org/x/net` → v0.64.0.
- `go build ./...` — exit 0.
- Full suite (six chunks, canonical flags): 128/128 packages covered, only failing package cmd/workspace-agentd with the 9-test environmental set classified above (2 + 6 + 1; the 6-family and parity-gate verified: `env -u GH_TOKEN` → 5/6, base-worktree reproduction FAIL-identical, parity gate ok 23.5s alone).
- govulncheck (v1.11.0, DB 2026-12-11): pre-bump exit 3 / post-bump exit 3 (stdlib-only) / GOTOOLCHAIN=go1.26.12 simulation **exit 0**.
- Build-image Go version: registry config blob for `golang:1.26@sha256:5c3f3f28…` → GOLANG_VERSION=1.26.10, GOTOOLCHAIN=local (overridden to auto by both Dockerfiles' `ENV GOTOOLCHAIN=auto` — api/Dockerfile:13, controller/Dockerfile:13).
- go1.26.12 published: `golang.org/toolchain@v0.0.1-go1.26.12.linux-amd64` on proxy.golang.org.
- CI on the PR head: the govulncheck lane is red (stdlib-only, matrix row 2's exact shape — expected and documented here); all other lanes expected green (no production diff).

## Blockers

- None. The follow-up story (toolchain 1.26.12 completion: go.mod directive + the remaining ~20 workflow pin lines, 01fbe2d50+cea869e09 shape minus the scan lane already moved by #2337) is ready to charter with this worklog as its evidence base.

## Round 2 — main moved under the story: the bump converged, the lane went green (2026-12-14 16:00–16:40Z, same claim)

**What happened:** origin/main moved bf99a51da → bf1dbe38 mid-session (13:05 UTC, while the suite chunks ran): PR **#2337** (the canary stdio-scanner lane) carried the SAME x/net bump as a drive-by — `go.mod`/`go.sum` byte-identical to mine (`git diff origin/main HEAD -- go.mod go.sum` empty: v0.64.0 + crypto 0.60.0, sync 0.25.0, sys 0.50.0, term 0.48.0, text 0.44.0, mod 0.42.0, tools 0.52.0 — the same `go get` resolution, fleet-converged on the same fix), **and** bumped `security-scan.yml`'s `go-version` pin 1.26.11 → **1.26.12** (the ONLY workflow file it touched; the ~20 other pins remain 1.26.11). Charter rule followed: rebased onto origin/main inside the worktree — the dep hunks became no-ops, the PR is now docs-only vs the new main (CHANGELOG + COORDINATE + this worklog).

**The lane is GREEN on the PR head's CI run — deliverable 3 achieved:** run 49330070687 / job 151796493646 on merge ref f6471a1 (my head 68b253ab8 ⊕ main bf1dbe38):

```
govulncheck (Go vulns)  pass  33s
=== Symbol Results ===
No vulnerabilities found.
Your code is affected by 0 vulnerabilities.
This scan also found ... 1 vulnerability in modules you require, but your code
doesn't appear to call these vulnerabilities.   ← GO-2026-6911 (mcp-go, uncalled)
```

The job's env dump settles the mechanism: `GOTOOLCHAIN: local` in the scan step (setup-go@v6 pins it — the runner does NOT auto-download) and `Setup go version spec 1.26.12 ... Acquiring 1.26.12` — the merged tree's scan pin (1.26.12 from #2337) IS the scan toolchain, and go1.26.12's stdlib is clean. Matrix row 3's exit-0 prediction is CONFIRMED by a real CI run, not just simulation.

**Assessment deltas this forces (honest updates, not retractions):**

- The x/net half of the story is DONE ON MAIN (#2337's byte-identical bump); this PR's dependency half converges to a no-op — the PR carries the story's documentation (worklog + CHANGELOG + COORDINATE), the assessment, and the verification.
- The stdlib follow-up SHRINKS but does NOT vanish: the scan lane's half is closed (#2337 moved its pin), but `go.mod` still says `go 1.26.11`, ~20 workflow pins are still 1.26.11, and the Docker builders still build the shipped binaries on the go.mod directive (GOTOOLCHAIN=auto inside the image overrides the base's local) — **the shipped stdlib is still go1.26.11 until the directive moves**. The follow-up remains the 01fbe2d50+cea869e09 shape: go.mod directive → 1.26.12 + the remaining pin lines (+ optional digest bump hygiene).
- CI lanes on the merged tree: `Detect docs-only change` pass → the heavy lanes skip for this PR (docs-only diff); `Gitleaks` pass, `Trivy` pass, `govulncheck` **pass**; `Lint` + `review` ran on the rebased head.

**Re-round evidence:**

- Rebase: `GIT_DISCOVERY_ACROSS_FILESYSTEM=1 git rebase origin/main` — clean, docs-only on bf1dbe38e (the dep hunks became no-ops); `git diff origin/main --stat` = 3 docs files only.
- CI (pre-rebase head's merge ref, same merged tree content): govulncheck pass 33s, gitleaks pass, trivy pass — job logs captured in-tree-adjacent (/tmp/gov-ci.log) and quoted above.
- Byte-identity of the converged bump: `git diff origin/main HEAD -- go.mod go.sum` → empty.

## Blockers (pre-round-2 record, superseded above)

- None for this story's scope. The lane-green criterion is explicitly unmet-by-design (see above) — the follow-up story (toolchain 1.26.12: go.mod directive + 22 workflow pin lines, 01fbe2d50+cea869e09 shape) is ready to charter with this worklog as its evidence base.

## Round 3 — review round 0 verdict addressed: the lane-green citation re-pointed to a run that actually executed on the PR head (2026-12-14 16:45–17:05Z, same claim)

**The verdict:** the injected reviewer filed **CHANGES_REQUESTED** on head `cc7448ad0` (round 0, docs lane) with two findings:

1. **docs-truth** (`govuln-green-run-head-attribution`, CHANGELOG.md:18 + COORDINATE.md:20): both asserted "GREEN on the PR head's run (job 151796493646)" — but the jobs API shows that job's `head_sha=68b253ab8`, the pre-rebase head the rebase rewrote away, not the PR head `cc7448ad0`. The worklog's own Round 2 attribution was precise ("run 49330070687 / job 151796493646 on merge ref f6471a1, my head 68b253ab8 ⊕ main bf1dbe38"); the CHANGELOG (permanent record) and the COORDINATE row (read-before-work source of truth) had compressed it into a false head-attribution. Fair finding — an auditor following the CHANGELOG would have validated the wrong SHA.
2. **style** (worklog-missing-template-sections, README-LLM rule 9): `## Tests Run`, `## Next Steps`, `## Files Modified` absent from this worklog. Advisory; fixed in the same pass (below).

**The fix — re-citation, not rewording, because the truth improved under us:** a govulncheck run has since landed on the actual PR head — **run 49332741409 / job 151806073006, `head_sha=cc7448ad0bf107b9d717d481205875fe69c75564`** (verified from the jobs API record, not inferred from the run display), conclusion success, 31s, started 16:17:20Z. Job log quoted verbatim:

```
Setup go version spec 1.26.12 → Acquiring 1.26.12        ← the merged tree's scan pin (#2337)
GOTOOLCHAIN='local'  /  env: GOTOOLCHAIN: local           ← setup-go@v6 pins local: the pin IS the scan toolchain
=== Symbol Results ===
No vulnerabilities found.
Your code is affected by 0 vulnerabilities.
This scan also found 0 vulnerabilities in packages you import and 1
vulnerability in modules you require, but your code doesn't appear to call these
vulnerabilities.                                          ← GO-2026-6911 (mcp-go, uncalled, documented above)
```

CHANGELOG.md:18 and the COORDINATE.md row now cite run 49332741409 / job 151806073006 **with the head sha in the citation** — the misattribution class (citing a run whose head_sha was silently rewritten by a rebase) is closed by pinning the SHA into the permanent record. This commit also repairs the board handoff: the story's failed in_review attempt recorded at 16:50:30Z chased exactly this misattributed evidence.

- All other lanes on the head-SHA run tree: `Detect docs-only change` pass (21s — the heavy build/test lanes skip for a docs-only diff, by design), `Lint` pass (4m11s), `review / review` pass, `Gitleaks` pass, `Trivy` pass, `Detect secrets-suite changes` pass.
- The go.mod/go.sum surface remains untouched and byte-identical to origin/main (the #2337 convergence stands: `git diff origin/main HEAD -- go.mod go.sum` = empty).

## Round 4 — the merge incident: the post-approval rewrite shipped a doubled CHANGELOG to main; the citation truth repaired + the guard pinned (2026-12-15, claim a03fbc75)

**What the final review caught (round 2, CHANGES_REQUESTED @ 2026-12-14T20:47:59Z, head `7bf60726b` — submitted AFTER the 20:32:43Z merge):** the approved heads (`cc7448ad0`, `69999b2da`) were replaced at 20:32:28–36Z by a rewritten pair (`64172f2d2` → `7bf60726b`) whose CHANGELOG.md had DOUBLED the file's content (every version header 64× at the merge base d8b3b0105 → 256× at the head; 20,693 → 57,752 lines, +37,059 net duplicates), and the squash-merge (`f7f1bc7fb`) shipped that corruption to main. The rewrite also resurrected the round-0-flagged stale bullet (the job-151796493646 misattribution Round 3 had deleted) beside its corrected twin, and left the lane-green citations pointing at heads the rewrites removed. Everything else checked out: the go.mod/go.sum convergence story, the assessment, the mandated sections.

**The two findings, dispositioned:**

1. **changelog-full-history-duplication** — repaired ON MAIN before this session opened: `45017cd48` ("chore(changelog): restore [0.44.47] + collapse the stacked duplicate headers") collapsed the stacked headers and restored [Unreleased]; the release train (0.44.48–0.44.50) kept it clean. Verified today at main @ de1ad63be: 194 version headers, 194 unique, 10,638 lines. What the main-side repair could NOT do was prevent the class — this repair PR adds the review-demanded pin: `pkg/repolint/changelog_duplicate_headers.go` (`ChangelogDuplicateHeadersCheck`, wired into cmd/repolint as `runChangelogDuplicateHeaders`) fails the lint on any CHANGELOG.md `## [ … ]` heading appearing more than once outside a fenced block, with the #2344 incident as the report's provenance; the test family includes a live-tree pin so the suite redds at the exact commit that ever doubles the ledger again. Born-red: the fixture reproduces the shipped stacked-header shape (3×) and fails; main's clean ledger passes.
2. **govuln-green-run-head-attribution (still-open at the review)** — repaired by THIS PR: the stale bullet deleted from the [0.44.47] entry; the surviving citation re-pointed to **run 49386057148 / job 151997295553, head_sha `7bf60726b`** (jobs-API-verified success, "No vulnerabilities found", go1.26.12) — the sharp one: `git rev-parse f7f1bc7fb^{tree}` == `7bf60726b^{tree}` (`5b6013dbaa3c9ef701cdcb222d91eb8ec712af87`), so the run scanned exactly the tree that landed on main. The two superseded runs (49330070687 @ pre-rebase `68b253ab8`; 49332741409 @ pre-rewrite `cc7448ad0`) stay cited as labeled history so no auditor chases a rewritten SHA. Post-merge the lane has stayed green on main itself (5 consecutive Security-scan successes through tip de1ad63be, 2026-12-15).

**The record's residue this PR also fixes:** the COORDINATE row now carries the merge state (PR #2344 MERGED, squash `f7f1bc7fb` @ 20:32:43Z), the incident, the main-side repair, and the re-pointed citation; the [Unreleased] CHANGELOG entry documents both dispositions; the [0.44.47] entry's worklog reference corrected NNNN → 1409 (the repolint-assigned number). Beyond the repolint rule + tests, no production code: the dep half stands as merged (x/net v0.64.0 on main; `go mod tidy` clean re-verified today).

## Tests Run

Local (all on this branch, go1.26.11 toolchain unless noted; the full matrix with per-chunk commands is in ## Evidence):

- `go mod tidy` — clean (no diff beyond the version pins).
- `go build ./...` — exit 0 (no API breakage from the x/net bump).
- Full suite, CI's canonical form `go test -timeout 1500s -race -count=1 ./...` (ci.yml:501), run in six chunks covering all 128 packages — green except cmd/workspace-agentd's documented pre-existing environmental set (9 failures classified: 2 sandbox-signal documented + 6 GH_TOKEN runner-env reproduced byte-identically on pristine main @ bf99a51da + the #2261 parity-gate load-flake, passes alone ok 23.5s). Outcomes in ## Evidence.
- govulncheck v1.11.0: pre-bump exit 3 → post-bump exit 3 (stdlib-only) → `GOTOOLCHAIN=go1.26.12` simulation exit 0 — the matrix in ## Work Completed.

CI (PR #2344):

- **govulncheck (Go vulns): pass** — run 49332741409 / job 151806073006 on head sha `cc7448ad0` (the Round 3 re-citation; log quoted above).
- **govulncheck (Go vulns): pass on the MERGED tree** — run 49386057148 / job 151997295553, head sha `7bf60726b`, jobs-API-verified success ("No vulnerabilities found", go1.26.12); `git rev-parse f7f1bc7fb^{tree}` == `7bf60726b^{tree}` so this run scanned exactly the tree that landed on main. Main's own post-merge Security-scan lane: green through de1ad63be (2026-12-15).
- `Detect docs-only change` pass → heavy build/test lanes skip by design (docs-only diff); Lint, review, Gitleaks, Trivy, secrets-suite detect: pass on the same head.

## Next Steps

1. The reviewer's round 1 on the re-cited head — if approved, the story hands off for merge (docs-only; the dependency half already on main via #2337).
2. **The follow-up story is ready to charter** (the toolchain 1.26.12 completion): go.mod's `go 1.26.11` directive → 1.26.12 (one line) + the ~20 still-stale `go-version: "1.26.11"` workflow pin lines across 15 files → 1.26.12 (the 2026-11-15 precedent shape, 01fbe2d50 + cea869e09, minus the scan lane already moved by #2337). Until it merges, the CI scan lane is green but the SHIPPED binaries still build on go1.26.11 via the go.mod directive (GOTOOLCHAIN=auto in both Docker builders). This worklog + the Round 2/3 empirical matrix are its evidence base; matrix row 3 (exit-0 simulation) is its prediction.
3. Optional hygiene in the same follow-up: bump the two Dockerfile digests off the go1.26.10-base `golang:1.26@sha256:5c3f3f28…` (correctness-neutral under GOTOOLCHAIN=auto).
4. Out of scope, recorded: GO-2026-6911 in mcp-go@v0.54.0 (uncalled; fix is a major-version jump — its own story).

## Files Modified

This session (rebase-adjusted — the dep surface converged away onto main's identical #2337 resolution):

- `go.mod`, `go.sum` — the x/net v0.62.0 → v0.64.0 bump + sibling x/ pins (landed pre-rebase; the rebase onto main @ bf1dbe38e made the hunks no-ops: byte-identical to main, so the merged tree carries them via #2337)
- `CHANGELOG.md` — [Unreleased] Fixed entry: the bump, the assessment, the lane-green citation (re-cited to the head-SHA run in Round 3)
- `COORDINATE.md` — the Active Claims row (same re-citation applied)
- `worklogs/1409_2026-12-14_govuln-x-net-bump.md` — this worklog (new)
- No production code touched — the diff surface is go.mod/go.sum (converged) + docs, per the story's acceptance criterion.

Round 4 (the citation-truth repair leg, branch `docs/govuln-2344-citation-truth` off origin/main @ de1ad63be):

- `pkg/repolint/changelog_duplicate_headers.go` (NEW) — the duplicate-version-header rule (`ChangelogDuplicateHeadersCheck`), the review-demanded pin for the #2344 corruption class.
- `pkg/repolint/changelog_duplicate_headers_test.go` (NEW) — the rule's test family (clean/detector/missing/fenced/live-tree/first-occurrence pins).
- `cmd/repolint/main.go` — `runChangelogDuplicateHeaders` runner + registration (one call site, adjacent to the merge-conflict-marker check).
- `CHANGELOG.md` — [Unreleased] Fixed entry (both dispositions) + the [0.44.47] citation re-point + the NNNN→1409 correction.
- `COORDINATE.md` — the row's merge state, incident record, and re-pointed citation.
