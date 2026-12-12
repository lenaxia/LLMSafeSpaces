# NNNN — The frozen disk mirror: freshness-stamp the CRD so a dead statusz poll can never nag forever (#2291)

Task `tsk-lacy-stockade-mows` (epic `epc-slick-mosaic-remembers`, project
`restart-resilience`). Issue #2291: the in-workspace disk notice fired the
identical **92%** reading four-plus consecutive times over ~an hour while the
actual filesystem went 97% → 51% and **stayed** there (11.5 GB reclaimed).

## Root cause

The notice injector (`pkg/agent/systemnotices`, `Wrap` at the Adapter seam,
injected on EVERY Send when ratio ≥ 0.90) reads the **Workspace CRD's
`Status.DiskUsedBytes`** — the value the controller mirrors from agentd's
`/v1/statusz` **only on successful polls**
(`controller/internal/workspace/health.go`, `enrichAgentStatus`). When the poll
stops completing (this pod restarted 22:15; the controller's
`workspace-pw-<id>/admin-token` bearer presumably 401s on every scrape), the
CRD keeps its LAST value indefinitely. The mirror froze at 92% while the live
filesystem dropped to 51% after a cleanup, and every subsequent user message
carried the stale warning. The injector had **no freshness signal** and no way
to know the reading was dead — and the controller's poll failure was a single
`V(1)` debug log line, so the auth drift was silent on both ends.

## The fix (three parts, as chartered)

1. **Freshness on the CRD** — `Status.DiskUsedAt` (`pkg/apis/.../workspace_types.go`),
   the successful-poll timestamp, stamped on every successful statusz read in
   the controller's disk-mirror branch. `DiskTotalBytes` was already an explicit
   field (stamped alongside since before this change). Surfaced through the API
   status read (`workspace_service.go` → `pkg/types.WorkspaceStatus.diskUsedAt`),
   the Go SDK type, and the frontend TS type, so a client can render *stale*
   instead of a confidently-wrong percentage.
2. **The injector refuses stale readings** — `WorkspaceDiskUsage.DiskUsage`
   now returns `observedAt` alongside the pair, and `withNotice` bounds the
   reading by age: older than the max-age bound (default **10 minutes**, env
   `DISK_NOTICE_MAX_AGE`, malformed/zero/negative falls back to the default) →
   **NO notice**, fail-safe — the same posture as a not-yet-scraped workspace
   (`total <= 0`). The zero Time (never scraped) also reads as stale. The
   wiring-layer source (`api/internal/app/app.go`, `crdDiskUsage`) reads the
   stamp off the CRD.
3. **The controller surfaces poll staleness** — a failed poll now increments
   `Status.StatuszConsecutiveFailures`, arms the `StatuszPollFailed` condition
   (True, reason `StatuszPollFailed`, message naming the consecutive count,
   the error, and the age of the last good disk read), bumps
   `llmsafespaces_workspace_statusz_poll_failures_total` (counter) and
   `llmsafespaces_workspace_statusz_consecutive_failures` (gauge), and logs at
   **Info** instead of `V(1)`. A completed poll resets the counter, clears the
   condition, zeroes the gauge. Never restarts the pod and never touches
   `AgentHealthy` — deep-status failure stays informational, it is merely no
   longer *silent*. The mirror itself is deliberately left frozen (the numbers
   keep their last value); only the stamp stops advancing, and that freeze is
   the observable signal.

Also: `phase_terminating.go` clears `DiskUsedAt` and the failure counter with
the rest of the disk mirror (a zero stamp reads as stale — a re-created
workspace can never inherit a "fresh" reading), and both CRD yamls
(`helm/crds/workspace.yaml` + the `deploy/flux/crds/` mirror, synced via
repolint) carry the two new status fields.

## Key decisions

- **Staleness bound `>= maxAge`, not `>`** — the charter's pin reads "10+
  minutes old → no notice"; `>=` makes exactly-10m stale, matching the wording.
- **Fail-safe = silence** (not a "stale data" notice): the notice exists to
  tell the user to free space; a dead reading gives the agent nothing truthful
  to say. Silence is also the established posture for unscraped workspaces.
- **A completed-but-unhealthy poll resets the failure counter** (it reached the
  pod and authenticated) but still does not stamp `DiskUsedAt` — the unhealthy
  path never mirrors (data may be corrupt), so its freeze is the fail-safe
  posture, not auth drift.
- **The condition auto-clears by removal** (absent = steady state), matching
  the `DiskPressure`/`MemoryPressure` shape, rather than flipping to False.
- **Scope held at the injector**: the uploads disk gate and the proxy's
  critical-level check (`api/internal/handlers/uploads.go`,
  `proxy_handlers.go`) also read the CRD mirror but are separate consumers —
  the charter names the injector. Noted as follow-up candidates below.
- The interface extension (`observedAt` return value) is NOT an adapter verb —
  the charter's pin gate expected exactly that.

## Pins (born-red)

- `pkg/agent/systemnotices/systemnotices_test.go` — stale-at-**0.97** (15m
  old) → NO notice (the charter's exact pin); fresh-at-**0.91** → warning;
  zero-observed (never scraped) → NO notice; the exact-max-age boundary →
  stale; `usageIsStale` unit pins; `envDurationOr` fallback pins.
- `controller/internal/workspace/health_freshness_2291_test.go` — the stamp
  lands and ADVANCES on the next successful read; the 401 poll freezes the
  mirror (bytes/total/stamp all unchanged) while the counter, condition
  (message names "1 consecutive" + "401"), and metrics record; the consecutive
  count climbs; recovery resets; and the **live class end-to-end**
  (`TestEnrichAgentStatus_StaleFrozenMirror_NoticeGoesSilent`): a fixture whose
  poll fails keeps a frozen `DiskUsedBytes` (92, ratio 0.92) but the real
  `systemnotices.Wrap` injector goes silent on every subsequent message once
  the stamp crosses the bound — with the fresh arm still warning as the
  control. Mutation-verified: disabling `usageIsStale` flips the e2e pin red.

## Review round r1 (CHANGES_REQUESTED) — remediation

Review ledger round 0 on `356ab0d` carried three findings; all remediated
in this branch's follow-up commit (regenerated, not hand-patched, where a
generator exists):

1. **`correctness` — stale generated deepcopy for `DiskUsedAt`**
   (`zz_generated.deepcopy.go`): regenerated via `hack/update-deepcopy.sh`
   (controller-gen) so `WorkspaceStatus.DeepCopyInto` emits the standard
   `*metav1.Time` guard — the copy owns its stamp instead of
   shallow-sharing the pointer across every informer-cache `Get` /
   fake-client copy. Regeneration output was byte-identical to the field
   ordering already in place (blob `5529bd23f`). Pin:
   `TestWorkspaceStatus_DeepCopyInto_OwnsDiskUsedAt`
   (`pkg/apis/.../workspace_types_test.go`) — copies a status with a set
   stamp, mutates the copy THROUGH the pointer, asserts the original
   unchanged.
2. **`robustness` — the poll-failure gauge never releases on no-pod
   exits**: added `clearStatuszPollGauge` (health.go, mirroring
   `clearAgentdSkewGauge`'s RC-A r1 convention) and called it from every
   indefinite no-pod exit — `handleTerminating`, `handleSuspending`,
   `suspendFromPreActive`, `restartAgentPod`, `reconcileAgentdDelivery`,
   and `handleActive`'s pod-gone / recovery-restart branches — so a
   workspace deleted or suspended while its polls were failing cannot
   hold the nonzero "disk mirror frozen" alert open forever. The
   cumulative failure COUNTER is deliberately kept (same policy as every
   other per-workspace counter); the alert reads the gauge only. Pins:
   `TestHandleTerminating_ClearsStatuszConsecutiveFailuresGauge`,
   `TestHandleSuspending_ClearsStatuszConsecutiveFailuresGauge`,
   `TestRestartAgentPod_ClearsStatuszConsecutiveFailuresGauge`
   (`health_freshness_2291_test.go`) — each arms the series, runs the
   transition, and asserts the series is already gone (the repo's
   `assert.False(DeleteLabelValues(...))` convention).
3. **`docs-truth` — spec/TS SDK lacked `diskUsedAt`**: added the field to
   `WorkspaceStatusResult` in `sdks/openapi.yaml` (with the
   frozen-mirror/stale-render description) and to
   `sdks/typescript/src/types.ts`; `make validate` in `sdks/` passes.
   The Go SDK and frontend type already carried it from the first commit.

The round-0 CI note (govulncheck failing on x/net 0.62.0 / go1.26.11
stdlib CVEs in untouched code) is unchanged and out of scope.

## Review round 2 (CHANGES_REQUESTED) — remediation

Round 1 verified three of four findings fixed and raised one residual
robustness finding (`statusz-gauge-leak-recovery`): the release surface
stopped short of the RC-A convention's own named sites, and the release
didn't reset the CRD counter.

- `enterRecovery` (recovery_policy.go — the single funnel for every
  failure class's Active exit) and `handleFailed`'s two no-pod self-heal
  branches (recovery.go — gen-bump→Pending and no-pod→Creating) now call
  `clearStatuszPollGauge` beside their `clearAgentdSkewGauge` calls, so a
  workspace cycling recovery (backoff window in Creating, no poll
  possible) or self-healing out of Failed no longer carries the stale
  frozen-mirror gauge through the no-pod window.
- `clearStatuszPollGauge` now ALSO resets
  `ws.Status.StatuszConsecutiveFailures` (single point, so every release
  site gets it): the release means "the old failure run is meaningless",
  so the first post-release poll failure re-arms a fresh series at 1,
  never `stale_count+1` for a run the rebuilt pod never saw — the exact
  parity `restartAgentPod` already has for `ConsecutiveHealthFailures`.
  The helper's comment was rewritten to enumerate the actually-covered
  sites (round 1 caught it claiming handleFailed coverage the code
  didn't deliver) and to document the counter-reset semantics.
- New pins: `TestEnterRecovery_ClearsStatuszConsecutiveFailuresGauge`
  and `TestHandleFailed_NoPod_ClearsStatuszConsecutiveFailuresGauge`
  (series deleted AND persisted counter back to zero);
  `TestRestartAgentPod_ClearsStatuszConsecutiveFailuresGauge` extended
  with the counter-reset assertion.

Reruns: `go build ./...` ok, `gofmt -l` clean, `go vet` clean,
`go test ./controller/internal/workspace/ -count=1` — ok (68s); the
v1 / systemnotices / metrics packages — ok.

## Review round 3 (CHANGES_REQUESTED) — remediation

Round 2 verified the r1 finding fixed but caught a regression my own
r2 counter reset introduced (`statusz-condition-linger-after-release`):
with the counter zeroed at release, `recordStatuszPollSuccess`'s
counter==0 early return meant the ONLY remover of the
`StatuszPollFailed` condition never ran — a workspace with a failing
poll run that rebuilt healthy would carry the stale `True` condition
("poll failed N consecutive time(s)… frozen since") forever.

- `clearStatuszPollGauge` now folds in
  `removeCondition(ws, v1.WorkspaceConditionStatuszPollFailed)` — the
  release retires the whole old run: gauge, counter, AND condition.
  `recordStatuszPollSuccess`'s early return is now safe (if the counter
  is 0, either no run ever armed the condition, or the release that
  zeroed the counter retired it); its comment documents the two-remover
  invariant.
- New pin: `TestRestartAgentPod_ReleaseRetiresStatuszPollFailedCondition`
  — arms the condition via a real `recordStatuszPollFailure`, releases
  via `restartAgentPod`, asserts the condition is absent after the
  release AND after the next successful poll (plus the counter at 0).

Reruns: `go build ./...` ok, `gofmt -l` clean, `go vet` clean,
`go test ./controller/internal/workspace/ -count=1` — ok (68s); the
v1 / systemnotices / metrics / types packages — ok.

## CI lint round 4 (Lint check red on the approved head) — remediation

Round 3 approved, but the head's CI **Lint** job (golangci-lint v2.13.1)
was red: staticcheck **QF1008** on the r1 deepcopy pin —
`ws.Status.DiskUsedAt.Time.After(...)` selects `After` through the
embedded `time.Time` field. `metav1.Time` shadows `Before`/`Equal`
(with pointer receivers) but NOT `After`, so the promoted
`DiskUsedAt.After(...)` form is equivalent and is what staticcheck
requires. The earlier local gates (gofmt/vet) cannot see QF1008 —
golangci-lint was not installed in this pod, which is exactly how it
slipped through; the CI run is the first thing that saw it.

- One-line fix in `workspace_types_test.go`: the receiver's embedded
  `Time` selector comes off (the argument's `.Time` stays — a field
  access converting `*metav1.Time` → `time.Time`, not flagged).
- golangci-lint v2.13.1 (the exact CI version) installed locally
  (GOBIN=/tmp/gobin): `golangci-lint run --timeout=5m` — **0 issues**.

Reruns: the pin passes verbosely; `go test
./pkg/apis/llmsafespaces/v1/ -count=1` — ok; `go test
./controller/internal/workspace/ -count=1` — ok (68s); `gofmt -l`
clean, `go vet` clean; `./bin/repolint` — all checks passed.

## Blockers

None.

## Tests Run

- `go test ./pkg/agent/systemnotices/ ./controller/internal/metrics/ ./pkg/apis/llmsafespaces/v1/ ./pkg/types/ -count=1` — ok.
- `go test ./controller/internal/workspace/ -count=1` — ok (68s).
- `go test ./api/... -count=1` — ok.
- `go test ./... -count=1` — 108 packages ok; the only failures are
  `cmd/workspace-agentd`'s `TestPiRefreshEnv*` / `TestPiSupervisor_*` /
  `TestPiChildCmd_*` / `TestSupervisePiSubprocess*` — the **known-unrelated**
  pod-env class (GH_TOKEN parent-env collision; sandbox), verified failing
  identically on the pristine checkout with none of this branch's changes, and
  green on CI per the charter.
- `go test ./... -count=1` in `sdks/go` — ok. `gofmt -l .` clean.
  `./bin/repolint` (incl. CRD flux-mirror sync) — all checks passed.
  golangci-lint v2.13.1 (the exact CI version, GOBIN=/tmp/gobin) —
  `golangci-lint run --timeout=5m` **0 issues** (round 4: installed
  locally after the CI Lint failure caught QF1008); frontend
  `tsc --noEmit` could
  not run (no node_modules) — the TS change is an optional-field-only addition
  to `frontend/src/api/types.ts`.

### Review-r1 remediation runs (post pod-restart re-verification)

The worker session survived two pod restarts (04:23, 04:24) mid-remediation;
the uncommitted tree was re-verified from scratch before pushing: `go build
./...` ok; `gofmt -l .` clean; `hack/update-deepcopy.sh` re-run (output
byte-identical, blob `5529bd23f`); `make validate` in `sdks/` — OpenAPI spec
valid; `go test ./controller/internal/workspace/ -count=1` — ok (68s);
`go test ./pkg/apis/llmsafespaces/v1/ ./pkg/agent/systemnotices/
./controller/internal/metrics/ ./pkg/types/ ./api/... -count=1` — all ok;
the six `TestEnrichAgentStatus_*` freshness pins and the four new
review-round pins listed above pass verbosely.

## Next Steps

- The operator merges; the CRD schema (two new status fields) rides the
  release-train CRD gate.
- For the CURRENT freeze on the incident workspace: the notice stops on its
  own once the controller runs the new code (a forced reconcile re-stamps or
  the bound trips); check the controller logs for statusz 401s on that pod —
  the admin-token drift (pod restart at 22:15 is the candidate event) deserves
  its own follow-up.
- Follow-up candidates (out of this story's scope): the uploads disk gate and
  the proxy's critical-level check still read the CRD mirror without a
  freshness bound; consider routing them through the same bounded source.

## Files Modified

- `pkg/apis/llmsafespaces/v1/workspace_types.go` — `DiskUsedAt`,
  `StatuszConsecutiveFailures`, `WorkspaceConditionStatuszPollFailed`,
  `ReasonStatuszPollFailed`.
- `controller/internal/workspace/health.go` — stamp on success;
  `recordStatuszPollFailure` / `recordStatuszPollSuccess`.
- `controller/internal/workspace/phase_terminating.go` — clear the stamp and
  counter on terminate.
- `controller/internal/metrics/metrics.go` — the two poll-failure metrics.
- `pkg/agent/systemnotices/systemnotices.go` — `observedAt` on the interface,
  the max-age bound (`usageIsStale`, `envDurationOr`, `DISK_NOTICE_MAX_AGE`).
- `api/internal/app/app.go` — `crdDiskUsage` returns the stamp.
- `api/internal/services/workspace/workspace_service.go` — surface
  `diskUsedAt`.
- `pkg/types/workspace.go`, `sdks/go/types.go`, `frontend/src/api/types.ts` —
  `diskUsedAt` on the status DTOs.
- `helm/crds/workspace.yaml`, `deploy/flux/crds/workspace.yaml` — the two new
  status fields.
- `pkg/agent/systemnotices/systemnotices_test.go` — the injector pins.
- `controller/internal/workspace/health_freshness_2291_test.go` — the
  controller + end-to-end pins (new file).
- Review r1: `pkg/apis/llmsafespaces/v1/zz_generated.deepcopy.go`
  (regenerated), `workspace_types_test.go` (deepcopy pin),
  `controller/internal/workspace/health.go` (`clearStatuszPollGauge`),
  `phase_terminating.go` / `phase_suspend.go` / `phase_active.go` /
  `agentd_update_policy.go` (gauge-release call sites),
  `health_freshness_2291_test.go` (three release pins),
  `sdks/openapi.yaml` + `sdks/typescript/src/types.ts` (`diskUsedAt`).
- Review r4 (CI lint): `pkg/apis/llmsafespaces/v1/workspace_types_test.go`
  (QF1008 — the promoted `After` form on the deepcopy pin's receiver).
