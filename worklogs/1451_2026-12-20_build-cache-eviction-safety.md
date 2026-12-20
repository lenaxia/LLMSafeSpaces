# Worklog: the build-cache EmptyDir eviction kill → memory-backed tmpfs with a derived bound (#2420 item 1, design 0080 lane C)

Task `tsk-upland-scallop-endures` (epic: #2420 Platform stability residual gap — the six
open classes closed at the root). Issue #2420 item 1, design 0080 §1.1 lane C (the
file map's class-1 row and the §3.1 pin map are the checklist). Lane key `cache-eviction`,
worktree `/workspace/wt-2420-cache-eviction`, branch `fix/2420-cache-eviction` off
origin/main.

## The salvage inheritance (honest resume note)

The charter embedded a deposition pointer ("branch fix/2420-liveness-renewal, head
d69ed9ab1c06, uncommitted worktree changes were present at deposition"). Verified before
inheriting: that branch is the **class-2 lane's** claim commit (`chore(coordinate): claim
the #2420 class-2 lane (liveness-renewal retry/backoff, tsk-tranquil-sleeper-sweeps)`) —
a parallel lane, not this one; no remote branch exists for it or for this lane, so there
was **no pushed work to inherit**. The pointer's operative sentence — *uncommitted
worktree changes were present at deposition* — resolved to THIS lane's worktree:
`/workspace/wt-2420-cache-eviction` carried the full uncommitted fix (13 modified files +
the new chart pin), with the COORDINATE.md claim row already in place. This session
**inherited and verified** the diff file-by-file against design 0080's §2 class-1 row and
§3.1 pin map, completed what was missing (the worklog, the born-red evidence runs, the
commit), and did not redo any of the landed work. Nothing was restarted cold.

## Delivered

### The fix — the eviction-safe strategy (design 0080 §1.1's tmpfs/size-bounded variant)

`controller/internal/workspace/pod_builder.go` — the `build-cache` volume moves off the
disk-backed emptyDir (`Medium: ""`, fixed 8Gi `SizeLimit`, enforced by kubelet EVICTION)
to **memory-backed tmpfs** (`Medium: Memory`) with a **DERIVED** `SizeLimit`:
`buildCacheSizeLimitFor(memLimit, ceiling)` = **min(memoryLimit/4, ceiling)**, ceiling
default 8Gi (the #1758 addendum's bound, kept as the fleet-wide RAM ceiling). The trade
is re-grounded:

- The bound's enforcement becomes **ENOSPC on the build** — regenerable state fails
  regenerably, visibly, recoverably in-turn — while the **pod stays alive**. The
  0.44.48–.51 window's kill (pods evicted mid-turn while lanes ran, issue #2420) is
  unreachable from cache growth alone.
- tmpfs consumes **no node disk**, so the second kill path (node-disk consumption feeding
  kubelet's disk-pressure eviction — neighbors died too) is gone outright.
- Because tmpfs pages charge the container's **memory cgroup**, the naive Memory flip
  would have opened a third kill path (cgroup OOM); the `/4` fraction keeps cache growth
  ALONE strictly below the OOM threshold and scales the cache with the memory the pod
  already reserved (2Gi-limit workspace → 512Mi cache; 64Gi lane → the 8Gi ceiling).
- The economy survives the strategy change: `GOCACHE=/sandbox-cache/go-build` and
  `GOTMPDIR=/sandbox-cache/gotmp` still point OFF the PVC at the volume (the #1758
  relocation is not reverted; the PVC-fill fix stands).

The strategy is the design's chosen variant: **not** a PVC-backed persistent cache (that
would reintroduce the PVC fill #1758 stopped) and **not** a controller-side prune arm
(design §3.1 marks `TestPin_BC_CachePruneBoundsBeforeEviction` "(if the eviction-safe
strategy is chosen)" — i.e. the prune-arm strategy; under tmpfs the bound is enforced by
the kernel's tmpfs size cap, so there is no prune arm to pin; this lane pins the bound
itself instead).

### The operator knob (the #1507 plumbing precedent)

`controller.workspaceBuildCacheSizeLimit` (helm values) →
`--workspace-build-cache-size-limit` (controller-deployment arg) → the flag +
`validateWorkspaceBuildCacheSizeLimit` boot validation in `controller/main.go` (empty
dormant; unparseable/non-positive REFUSES startup — the silent-no-op-knob class, the
#2265-M2 precedent) → `SetupControllers` (`controller/internal/controller/controller.go`)
→ `WorkspaceReconciler.BuildCacheSizeLimit` (`reconciler.go`) → the ceiling arm of the
derivation. The dial can **lower** the fleet-wide ceiling but can never lift the bound
past the `memoryLimit/4` fraction — the #2420 invariant is not dialable away.

### The pins (design 0080 §3.1, born-red per the #2416 procedure)

- **`TestPin_BC_EvictionSafeCacheStrategyKeepsPodAlive`** (Tier 1,
  `controller/internal/workspace/build_cache_test.go`): LEG 1 — the disk-backed shape
  (empty `Medium`) is asserted GONE (`Medium == StorageMediumMemory` required); LEG 2 —
  the bound must sit strictly below the container's memory limit AND at ≤ limit/4 (the
  derived margin); LEG 3 — the concrete default-fixture instance pinned (512Mi request →
  2Gi limit → 512Mi cache); LEG 4 — the economy survives (GOCACHE/GOTMPDIR env + both
  subPath mounts still on every tooling container).
- **`TestPin_BC_BuildCacheSizeLimitDerivation`** (Tier 1): the pure function's table —
  7 cases covering the fraction binding, the ceiling binding, the knob lowering, the
  knob-cannot-lift invariant, and the unparseable fallback. Pins the formula
  (`memoryLimit/4`, BinarySI) so a refactor cannot quietly change the margin.
- **`TestPin_BC_BuildCacheSizeLimitKnobReachesPod`** (Tier 1): the reconciler field
  reaches the rendered pod spec (min(16Gi/4=4Gi, 1Gi) = 1Gi with the knob) and the knob
  arms on the tmpfs shape — no knob value may resurrect the disk-backed eviction shape.
- **`TestPin_BC_BuildCacheChartSurface_DefaultWiresNothing`** +
  **`TestPin_BC_BuildCacheChartSurface_OverrideReachesArgv`** (Tier 1, chart render,
  `helm/build_cache_chart_test.go` NEW): the chart→controller leg of the knob thread —
  the empty default renders NO arg (zero behavior change for untouched installs, the
  `workspaceTerminationGraceSeconds=0` off-posture precedent), an explicit override
  renders the flag on the controller Deployment (the #2402 r1 silent-no-op-knob class).

### Docs

- `docs/operator/storage.md` — the decision record amended: the "Disk-backed emptyDir:
  the build cache (#1758)" section retitled and carried forward with a `!!! warning`
  amendment (the two measured kill paths + the new shape), the volume-layout table/mermaid
  updated, and the "Why ephemeral-storage limits are not set" section amended (#2420 note:
  the eviction-based enforcement was the bug, the node-disk consumer is gone, the standing
  decision holds with logs as the only consumer).
- `platform_env.go` / `security_test.go` — the stale "disk-backed" comments corrected
  (the doc-truth class).
- `CHANGELOG.md` [Unreleased] — one bullet under a Fixed heading.
- `helm/Chart.yaml` — **version 0.12.41 → 0.12.42** (chart-convention bump;
  `appVersion` untouched — rides the release train).

## Born-red evidence (the #2416 A/B)

### The controller pin vs the EmptyDir shape

Surgical revert of the volume literal to the pre-fix shape (`Medium` absent,
`SizeLimit: ptrQuantity("8Gi")`, derivation call removed — `buildCacheSizeLimitFor` left
intact so the derivation pin proves it pins the formula, not the wiring), then:

```
$ go test ./controller/internal/workspace/ -run 'TestPin_BC' -count=1 -v
--- FAIL: TestPin_BC_EvictionSafeCacheStrategyKeepsPodAlive (0.00s)
    build_cache_test.go:199   # leg 1: Medium != StorageMediumMemory (the disk-backed shape present)
    build_cache_test.go:212   # leg 2: SizeLimit 8Gi >= memLimit (not strictly below)
    build_cache_test.go:214   # leg 2: SizeLimit 8Gi > memLimit/4 (the margin violated)
    build_cache_test.go:221   # leg 3: "512Mi" != "8Gi"
--- FAIL: TestPin_BC_BuildCacheSizeLimitKnobReachesPod (0.00s)
    build_cache_test.go:313,315   # the knob cannot reach the reverted fixed-8Gi shape
--- PASS: TestPin_BC_BuildCacheSizeLimitDerivation (0.00s)  # the formula pin stays green — it pins min(memLimit/4, ceiling), not the wiring
FAIL	github.com/lenaxia/llmsafespaces/controller/internal/workspace
```

Restored the fixed builder (byte-identical, `cmp` verified) → the same invocation:

```
$ go test ./controller/internal/workspace/ -run 'TestPin_BC' -count=1
ok  	github.com/lenaxia/llmsafespaces/controller/internal/workspace	0.022s
```

### The chart pin vs the dead-lever chart

Surgical removal of the `--workspace-build-cache-size-limit` render block from
`helm/templates/controller-deployment.yaml` (the values key documented, the template
silent — exactly the #2402 r1 finding's shape), then:

```
$ go test ./helm/ -run 'TestPin_BC_BuildCacheChartSurface' -count=1 -v
--- PASS: TestPin_BC_BuildCacheChartSurface_DefaultWiresNothing (0.20s)
--- FAIL: TestPin_BC_BuildCacheChartSurface_OverrideReachesArgv
    Error: rendered argv has no --workspace-build-cache-size-limit=4Gi  # the documented lever is dead
```

Restored the template → the same invocation `ok` (both chart pins green, 0.39s).
The revert+restore for both legs was done on byte-verified copies; the committed tree is
the fixed shape.

## Gates (all first-hand, this worktree)

- `go build ./controller/...` — clean.
- `go test ./controller/internal/workspace/ -count=1` — **ok 73.3s** (the full class
  package: the #1758 family, the security suite, the new pins).
- `go test ./helm/ -count=1` with helm v3.16.4 on PATH — **ok 89.7s** (the full chart
  render suite; the pins render through real `helm template` — no silent skips).
- `make helm-render` — clean (helm lint + template; required helm **v4.3.3**, matching
  CI's get-helm-3 "latest": the sandbox's first helm binary v3.16.4 failed the chart's
  `kubeVersion >=1.35.0-0` capability gate with its synthetic k8s 1.31 default — an
  environment version artifact, not the chart; the chart tests were never affected since
  they render with `--kube-version 1.35.0` explicitly).
- `make fmt-check imports-check vet` — clean.
- `golangci-lint run` — 2 pre-existing upstream `gosec` findings in
  `pkg/agent/configdelivery/configdelivery.go` (a package this diff does not touch; this
  branch's `pkg/` diff is empty); `golangci-lint run --new-from-rev=origin/main` —
  **0 issues** (the repo's new-findings discipline, the same rule the pre-commit hook
  applies via `--new-from-merge-base`). Toolchain note: the sandbox's Go install target
  is read-only (`/usr/local/share/mise/...`, the feat/2307-application precedent);
  goimports/golangci-lint were installed with `GOBIN=/tmp/opencode/go-bin` and lint run
  with an isolated `XDG_CACHE_HOME` (the shared HOME cache was lock-contended by
  sibling sessions).
- `make repolint` — **all checks passed** (migrations, worklog sentinels, chart drift,
  CRD drift, layout).
- Heavy suites: the class package is the scoped heavy suite for this lane; run serially,
  alone in the worktree. CI runs the full matrix on the PR.

## Chart-version discipline

`helm/Chart.yaml` `version: 0.12.42` (the chart-convention bump for the template +
values change); `appVersion: "0.44.55"` untouched (rides the release train). The
appversion-drift pin is green in the chart suite.

## Status

PR open with `Refs #2420`; handing to the review lane — the review lane owns the lease;
never self-merge.

## Salvage verification leg (2026-12-20, tsk-upland-scallop-endures)

The prior attempt deposed at `bbb768557` holding pushed work (PR #2426); this leg inherited
it per the salvage handoff — verified, not restarted. The AI review lane's verdict on that
head: **CHANGES_REQUESTED** with two findings, both confirmed first-hand and both fixed here
(the review's summary explicitly passes the core strategy: "the core strategy change is
sound and well-pinned ... Two defects keep this from landing").

**Finding 1 (correctness, `setup_wiring_envtest_test.go:93`) — fixed.** The
`SetupControllers` signature change (new trailing `workspaceBuildCacheSizeLimit string`)
was never compiled against the envtest-tagged packages; both call sites broke the
envtest lane on the deposed head (CI run 50577249681: `not enough arguments in call to
SetupControllers`, `[build failed]`). Born-red reproduced locally first-hand:

```
$ go vet -tags envtest ./controller/internal/controller/ ./controller/internal/controller/eventbuswiring/
vet: controller/internal/controller/setup_wiring_envtest_test.go:100:19: not enough arguments in call to SetupControllers
vet: controller/internal/controller/eventbuswiring/eventbus_wiring_envtest_test.go:89:19: not enough arguments in call to controller.SetupControllers
```

Fix: the default-ceiling `""` appended at both call sites (setup_wiring_envtest_test.go,
eventbuswiring/eventbus_wiring_envtest_test.go — the dormant posture, matching the test's
pre-0072 pin posture). Post-fix `go vet -tags envtest` on both packages: clean. The
tag-gated packages are invisible to the PR's earlier local gates (`go build ./controller/...`
compiles no test files; `go test` without `-tags envtest` skips them) — the envtest-tagged
vet is now part of this lane's gate list.

**Finding 2 (test-integrity, `controller/main.go:87`) — fixed.** The startup-refusing
validator shipped with zero tests while its #1507 sibling (`validateWorkspaceTerminationGrace`)
carries the full table. New `controller/main_buildcache_test.go` —
`TestValidateWorkspaceBuildCacheSizeLimit`, the main_grace_test.go shape, the review's
fix_cost verbatim: empty keeps the default ceiling (OK), `4Gi`/`512Mi` accept,
not-a-quantity/`0`/`-1Gi` refuse startup:

```
$ go test ./controller/ -run 'TestValidateWorkspaceBuildCacheSizeLimit' -count=1 -v
--- PASS: TestValidateWorkspaceBuildCacheSizeLimit (0.00s)
    --- PASS: .../empty_keeps_the_default_ceiling
    --- PASS: .../4Gi_accepts  --- PASS: .../512Mi_accepts
    --- PASS: .../not_a_quantity_rejects  --- PASS: .../zero_rejects  --- PASS: .../negative_rejects
```

**Rebase leg.** main advanced 7 commits under the branch (the #2425 storm fix, the v0.44.56
release train — its chart bump also claimed `0.12.42`, and both sides grew
CHANGELOG [Unreleased]). Rebased onto `origin/main`; the two conflicts resolved: the chart
bump re-rides the train as **0.12.43** (main's 0.12.42 shipped with appVersion 0.44.56),
the CHANGELOG bullet re-anchored in the merged main's [Unreleased]. appVersion untouched
throughout. Gates re-run at the rebased tip below.

## Gates (verification leg, all first-hand, this worktree)

- `go vet -tags envtest ./controller/internal/controller/ ./controller/internal/controller/eventbuswiring/` — **clean**
  (born-red above).
- `go test ./controller/ -run TestValidateWorkspaceBuildCacheSizeLimit -count=1` — **ok**
  (6/6 above).
- `go build ./controller/...` — clean. `go test ./controller/ -count=1` — **ok** (the new
  validation table rides the main package's suite).
- `go test ./controller/internal/workspace/ -count=1` — **ok 73.055s** (the full class package
  at the rebased tip: the #1758 family, the security suite, the new pins).
- `go vet -tags envtest` — clean (above).
- `go test ./helm/ -count=1` — **ok 55.020s** (real renders at the rebased tip; the chart pins
  render through real `helm template` — no silent skips).
- `make helm-render` — clean (helm v4.3.3, matching CI's get-helm-3 "latest").
- `make fmt-check imports-check vet` — clean.
- `golangci-lint run --new-from-rev=origin/main` — **0 issues** (the repo's new-findings
  discipline; the pre-existing upstream gosec hits are untouched).
- `make repolint` — **all checks passed** (migrations, worklog sentinels, chart drift,
  CRD drift, layout; the renumbered CHANGELOG's duplicate-header check green).

## Chart version note (the rebase's ride)

main's release train shipped chart 0.12.42 (appVersion 0.44.56) while this branch was under
review; the branch's template+values change re-rides as **0.12.43** (appVersion untouched).

## Re-verification by the inheriting pass (2026-12-20, post-deposition)

The inheriting session re-ran every gate at the rebased tip (`d0ab8a8b1`) before the
re-push — the salvage pointer's state was verified, not trusted:

- `go build ./controller/...`, `go vet -tags envtest` (both packages),
  `go test ./controller/ -count=1` (0.083s), `go test ./controller/internal/workspace/
  -count=1` (73.213s), `go test ./helm/ -count=1` — **all ok** (helm v3.22.2 on PATH,
  117.997s — real renders; the first helm-less invocation was a 0.038s SKIP, caught and
  re-run with helm on PATH — the skip guard in chart_test.go:75 is why "green" must
  always name its binary).
- `make fmt-check imports-check vet`, `golangci-lint run --new-from-rev=origin/main`
  (0 issues), `make repolint` — **all clean**.
- **Born-red re-proven at the rebased tip** (the surgical EmptyDir revert: derivation
  call neutralized, volume literal back to the disk-backed `SizeLimit: ptrQuantity("8Gi")`
  shape): `TestPin_BC_EvictionSafeCacheStrategyKeepsPodAlive` and
  `TestPin_BC_BuildCacheSizeLimitKnobReachesPod` **FAIL** (Medium ≠ Memory; 8Gi not below
  the limit nor ≤ limit/4; the knob cannot reach the fixed-8Gi shape) while
  `TestPin_BC_BuildCacheSizeLimitDerivation` stays **PASS** (the formula pin pins the
  formula, not the wiring). `git checkout` restore → all TestPin_BC **PASS** (0.020s),
  tree byte-identical.

## Status

PR #2426 re-pushed with the review fixes rebased onto main; back to the review lane — the
review lane owns the lease; never self-merge.

## Inheritance verification leg (2026-12-20, tsk-upland-scallop-endures, second salvage pass)

This session inherited the deposed state (PR #2426 @ `cd7fb76de`, the review-fix commit
already pushed) and verified it first-hand in a fresh environment — the salvage pointer was
treated as a starting point, never as verified truth. Findings:

- **Both round-0 review fixes verified green at the pushed head.** `go vet -tags envtest`
  on both envtest-tagged packages (the finding-1 compile break) — clean;
  `TestValidateWorkspaceBuildCacheSizeLimit` (the finding-2 table) — 6/6 PASS.
- **This environment shipped without helm** (the first `go test ./helm/` ran 0.040s — the
  silent-SKIP shape this worklog's earlier leg already warned about, caught again here).
  helm v4.3.3 installed fresh (`get.helm.sh`, matching CI's get-helm-3 "latest"); re-run
  with real renders: `go test ./helm/ -count=1` — **ok 35.528s**; `make helm-render` —
  **clean**; zero `emptyDir` artifacts in the rendered chart output.
- **All gates re-run first-hand at `cd7fb76de`**: `go build ./controller/...` clean;
  `go test ./controller/internal/workspace/ -count=1` — **ok 73.011s**; fmt/imports/vet
  clean; `golangci-lint run --new-from-rev=origin/main` — 0 issues; `make repolint` — all
  checks passed. CI-side on the same head: Envtest, Board suite (PG), Harness ABI, Lint,
  Security scan, Origin freeze pin green; **Workspace lifecycle (kind, CRD-skew) — green
  14m12s** (real pods on the new volume shape).
- **Born-red re-proven at the exact pushed head** (the surgical EmptyDir revert: derivation
  call neutralized to `_ =`, volume literal back to the disk-backed
  `SizeLimit: ptrQuantity("8Gi")` shape):
  `TestPin_BC_EvictionSafeCacheStrategyKeepsPodAlive` **FAIL**,
  `TestPin_BC_BuildCacheSizeLimitKnobReachesPod` **FAIL**,
  `TestPin_BC_BuildCacheSizeLimitDerivation` **PASS** (the formula pin pins the formula,
  not the wiring) — then `git checkout` restore: tree byte-identical (empty `git diff HEAD
  --stat`), same invocation **PASS 0.018s**.
- **Chart-version drift fixed in the PR body**: the body still said "0.12.41 → 0.12.42"
  from the pre-rebase leg; the chart actually rides **0.12.43** (main's release train
  shipped 0.12.42 with appVersion 0.44.56; appVersion untouched throughout). Body edited.
- **CI observed defect, not of this diff**: the PR Review workflow failed on
  `cd7fb76de` with "no verdict delivered … Attempts: 1 run + 1 salvage + 1 retry" and the
  prior head's attempt failed the same way — the reviewer lane delivered nothing through
  either channel (official review OR marker comment), i.e. a reviewer-side delivery
  failure, not findings against the diff. The failed job is re-run; the verdict lands on
  the newest head.

## The orchestrator-pickup verification leg (the salvage inherited, re-proven at the rebased head, 2026-12-20)

- **The deposited state verified, not trusted**: local `fix/2420-cache-eviction` ==
  `origin/fix/2420-cache-eviction` == PR 2426 head == `c41a03e6e67b` (the pointer's exact
  claim); PR 2426 OPEN, reviewDecision **APPROVED**; the worktree clean. The three pushed
  commits stand as deposited (the fix `3103d4fca`, the review fixes `cd7fb76de`, this
  worklog `c41a03e6e`).
- **Main drifted** (`4015dd2f4..ec081c7ff`): the #2420 item-6 lane merged (`923be1a52`,
  the resume-replay — whose `TestPin_BC_EvictionCutCarriesResumeMarker` composes with this
  lane's §3.1 fourth pin, landing through that PR) plus a repolint number-assignment
  commit. The drift touches `CHANGELOG.md` only, inside `[0.44.56]`; this lane's bullet
  sits in `[Unreleased]` — **rebase clean, zero conflicts**; the pushed branch is now
  `7938d0645` over `ec081c7ff`.
- **All gates re-run first-hand at `7938d0645`** (helm v4.3.3 re-installed — this
  environment ships without it, the silent-SKIP trap again): `make helm-render` — 1 chart
  linted, 0 failed; `make helm-chart-test` — **ok 100.652s** (real renders);
  `go build ./controller/...` + `go vet ./controller/...` +
  `go vet -tags envtest ./controller/internal/controller/...` — all clean;
  `go test ./controller/internal/workspace/` — **ok 73.241s**;
  `TestValidateWorkspaceBuildCacheSizeLimit` — PASS; fmt-check/imports-check/lint (0
  issues)/repolint (all checks passed) — clean.
- **The EmptyDir shape verified gone from the chart's surface**: the rendered controller
  manifest carries no `build-cache` volume (the workspace pod spec is the Go builder's
  product, per design 0080 §2 — the chart renders the ceiling ARGV
  `TestPin_BC_BuildCacheChartSurface_DefaultWiresNothing` +
  `_OverrideReachesArgv`, both PASS); the three remaining rendered `emptyDir`s are the
  pre-existing `tmp` scratch volumes on the api/controller/webhook pods, none of them
  `build-cache`.
- **Born-red re-proven at the exact rebased head** (surgical revert: the `Medium:
  StorageMediumMemory` line dropped — the disk-backed emptyDir-with-SizeLimit shape):
  `TestPin_BC_EvictionSafeCacheStrategyKeepsPodAlive` **FAIL** on Leg 1's Medium assert
  (the eviction-shape message fired verbatim); `git checkout` restore → same invocation
  **PASS**. The pin reddens on the EmptyDir shape, greens on the fixed template.

## The r1 advisory's fix leg — the claim row rides the true chart version (2026-12-20)

- Round-1's advisory finding (`coordinate-chart-version-stale-docs-truth`,
  COORDINATE.md:18) fixed: the claim row's chart clause now names **0.12.43**, the
  version `helm/Chart.yaml` actually carries at this head (main's train shipped 0.12.42
  under the rebase's base; the row kept the pre-rebase figure). Waive-not-taken: a waiver
  still ships the stale figure for the next lane session to inherit — the one-token fix
  rides this docs-only push.
- The rebased head's content-neutrality re-verified independently this leg: the tree diff
  between the pushed pre-rebase head (`c41a03e6e`) and the rebased branch carries ONLY
  main's evolution (the item-6 agentd merge's files, its CHANGELOG/COORDINATE lines,
  worklog 1457's rename) — zero lane-file drift; helm/, controller/,
  docs/operator/storage.md, and worklogs/1451 are byte-identical across the rebase.
- First-hand gate re-runs at `ea26866d8` + this leg (helm v4.3.3 via /tmp/opencode/bin):
  `make helm-render` — lint + real render OK; `make helm-chart-test` — ok 37.270s;
  `TestPin_BC_*` all three PASS (EvictionSafeCacheStrategyKeepsPodAlive,
  BuildCacheSizeLimitDerivation — 7 cells, BuildCacheSizeLimitKnobReachesPod); born-red
  re-proven in-hand: the `Medium` field line dropped from the build-cache volume → the
  pin **FAIL**s at build_cache_test.go:199 on the Medium assert (`"Memory"` → `""`, the
  eviction-shape message verbatim); restore → **PASS** (`-count=1`).

## The in_progress re-verification leg (2026-12-20, tsk-upland-scallop-endures, the claim-resumption pass)

The claim resumed after a platform interruption; the deposited state was verified, not
trusted (local == origin == PR head `ea26866d8`; the pointer head `c41a03e6e` confirmed as
the pre-rebase twin of `7938d0645` — same worklog message, superseded lineage, nothing
lost). First-hand runs at `ea26866d8`:

- `go build ./controller/...` — clean; `TestPin_BC_*` + the #1758 family — PASS (0.026s);
  `TestValidateWorkspaceBuildCacheSizeLimit` — ok; `go vet -tags envtest` (both
  envtest-tagged packages) — clean; the full class package `-count=1` — **ok 73.279s**;
  `go test ./helm/ -count=1` with helm v4.3.3 on PATH — **ok 36.857s** (real renders —
  the environment again shipped without helm; the silent-SKIP trap caught a third time);
  `make helm-render` — exit 0, 1 chart linted, 0 failed; `make fmt-check imports-check
  vet` — exit 0; `golangci-lint run --new-from-rev=origin/main` — **0 issues**;
  `make repolint` — all checks passed.
- **Born-red re-proven in-hand at the exact head** (surgical revert: the `Medium:
  StorageMediumMemory` line dropped → the disk-backed emptyDir-with-SizeLimit shape):
  `TestPin_BC_EvictionSafeCacheStrategyKeepsPodAlive` **FAIL** at build_cache_test.go:199
  on the Medium assert (`"Memory"` → `""`, the eviction-shape message verbatim); restore →
  same invocation **PASS** (0.089s), tree verified clean.
- CI on `ea26866d8` observed: Workspace lifecycle (kind, CRD-skew) **green 13m33s** (real
  pods on the new volume shape), Board suite (PG), envtest, Lint, Harness ABI, Origin
  freeze pin, Frontend — all green; the `review / review` workflow **failed to deliver a
  verdict again** (the reviewer-side delivery failure shape this worklog's third leg
  documented — not findings against the diff; reviewDecision still APPROVED from the
  prior head's review).

## Status

PR #2426 carries the r1 advisory fix (docs-only); the review lane re-runs on the newest
head — the review lane owns the lease; never self-merge.

## The post-merge verification leg (2026-12-20, tsk-upland-scallop-endures, the in_review deposit)

- **PR #2426 MERGED** — the orchestrator's squash `8627ce98a` on main at 10:13:48Z,
  reviewDecision **APPROVED** (the verdict landed after the delivery-failure re-runs the
  third and fifth legs documented — the failure was reviewer-side delivery, never findings
  against the diff). The merged content is this branch's fix + review-fix commits; the
  branch tip `451d873b9` = the merged squash + docs-only verification legs + the COORDINATE
  claim row (two-dot diff vs `origin/main`: COORDINATE.md, worklog 1451's legs — zero
  lane-file drift).
- **All gates re-run first-hand at `451d873b9`** — the helm trap caught a FOURTH time: the
  shared `/tmp/opencode/bin/helm` is v3.16.4 again (a sibling session's binary); the chart
  tests stay green under it (they render with `--kube-version 1.35.0` explicitly — the
  capability gate that bites `make helm-render` never engages in the test suite), while
  `make helm-render` ran with a fresh **v4.3.3** install:
  - `go build ./controller/...` — clean; `go vet ./controller/...` +
    `go vet -tags envtest ./controller/internal/controller/
    ./controller/internal/controller/eventbuswiring/` — clean.
  - `TestPin_BC_*` — all three PASS (0.022s);
    `TestValidateWorkspaceBuildCacheSizeLimit` — ok (0.032s).
  - `go test ./controller/internal/workspace/ -count=1` — **ok 73.239s** (the full class
    package).
  - `go test ./helm/ -count=1` — **ok 55.796s** (real renders; the binary named per the
    skip-guard discipline this worklog keeps repeating).
  - `make helm-render` (helm v4.3.3) — 1 chart linted, 0 failed;
    `make fmt-check imports-check vet` — clean; `make repolint` — all checks passed;
    `golangci-lint run --new-from-rev=origin/main` — **0 issues**.
- **The EmptyDir shape audited at the rendered surface** (acceptance criterion 1,
  first-hand): `helm template` (v4.3.3) — **zero `build-cache` volumes in the render** (the
  workspace pod spec is the Go builder's product per design 0080 §2; the chart renders the
  derived-bound ceiling argv); the only rendered `emptyDir`s are the three pre-existing
  `tmp` scratch volumes (api/controller/webhook), none named build-cache; the override
  `controller.workspaceBuildCacheSizeLimit=4Gi` wires
  `--workspace-build-cache-size-limit=4Gi` (the documented lever, alive).
- **Born-red re-proven in-hand** (acceptance criterion 2; the surgical revert: the
  `Medium: corev1.StorageMediumMemory` line dropped — the disk-backed
  emptyDir-with-SizeLimit shape): `TestPin_BC_EvictionSafeCacheStrategyKeepsPodAlive`
  **FAIL** (build_cache_test.go:199, the Medium assert),
  `TestPin_BC_BuildCacheSizeLimitKnobReachesPod` **FAIL** (build_cache_test.go:315),
  `TestPin_BC_BuildCacheSizeLimitDerivation` stays **PASS** (the formula pin pins the
  formula, not the wiring); `cmp`-verified restore → same invocation **PASS 0.019s**, tree
  clean.
- **CI residue, honest note**: the merged PR's rollup carries two failures —
  `review / review` (the reviewer-side delivery failure documented above; the verdict
  landed APPROVED on the final state) and `SDK Integration (live API canaries)` (live
  external canaries; a chart/controller diff touches no SDK surface). Every substantive
  lane — Workspace lifecycle (kind, CRD-skew K1–K4), envtest, Board suite (PG), full test
  suite + race, Lint, govulncheck, Trivy, Harness ABI, Origin freeze pin, Frontend,
  coverage delta, all nine image builds — green.
- **COORDINATE.md row 18's status clause** updated `in_progress` → `MERGED — PR #2426`
  (docs-only; rides this leg).

## Status

PR #2426 MERGED (the orchestrator's merge; never self-merged) — the story deposits to the
review lane with the merged PR as the artifact; the review lane owns the verdict.
