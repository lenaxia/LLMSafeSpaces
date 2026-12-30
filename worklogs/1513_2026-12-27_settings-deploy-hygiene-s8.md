# Worklog: Settings audit S8 — deploy-config hygiene + promoted env knobs

**Date:** 2026-12-27
**Session:** Story S8 of the settings audit (`/workspace/settings-audit/00-summary.md` §4; findings F22 promotions + F23). Board task tsk-noble-engine-squeals.
**Status:** Complete (PR open, awaiting review)

---

## Objective

1. Promote `LLMSAFESPACES_MAX_WORKSPACES_PER_USER` and `UPLOAD_MAX_BYTES` / `UPLOAD_TIMEOUT_MS` to instance settings that are read live, and remove the env reads.
2. Make one chart value arm both halves of the workspace event bus (05 §4 X10), and make `board.presenceV2=false` reach workspace pods (X9).
3. Add first-class `api.opencodeV2Delivery` / `api.agentdStateAuthority` values (05 §6 #3).
4. Fix the bad chart defaults from 05 §6 #9, remove the dead keys (`crds.install`, `kyverno`, `mcp.transport`; `inferenceRelayURL` was never in the chart), and show the session-quota caps in the session list.

---

## Work Completed

### Promoted settings (F22)
- `pkg/settings`: new keys `workspace.maxWorkspacesPerUser` (int, default 0 = unlimited, 0..10000), `uploads.maxBytes` (25 MiB, 1024..1 GiB), `uploads.timeoutMs` (300000, 1000..3600000). The registry defaults match the schema.
- `api/internal/server/router.go`: POST /workspaces reads the setting per request through `maxWorkspacesPerUser()`. The env read is gone. It still fails open on a nil service, a read error, or a count error, as before.
- `api/internal/handlers/uploads.go`: `resolveUploadLimits` reads both settings per request (precedence: test override > setting > code default; an out-of-range or failed read falls back to the default with a Warn). The same pair drives the local cap, the agentd-hop deadline, and two new forwarded headers, `X-LLS-Upload-Max-Bytes` / `X-LLS-Upload-Timeout-Ms` (`pkg/agentd` constants). The env package vars are deleted. `SetUploadSettings` is wired in `app.go` and normalizes a typed-nil `*InstanceService` to unset.
- `cmd/workspace-agentd/uploads.go`: the env reads are deleted. `uploadLimitsFromRequest` applies the forwarded headers after Basic auth and ignores values that are absent, malformed, below the floor or above the ceiling. It covers both the direct path and the staged (sidecar) path.

### Event bus / presenceV2 / regime flags (F23)
- `helm/templates/api-deployment.yaml`: `controller.workspaceEventbusAddr` now also renders `LLMSAFESPACES_BOARD_EVENTBUS_ADDR`, and `...PasswordSecret` renders `LLMSAFESPACES_BOARD_EVENTBUS_PASSWORD` as a secretKeyRef. The render fails on an address containing `@` or on a malformed NAME:KEY. The API config cross-fills LEASEEVENTBUS from EVENTBUS (config.go:1197-1208).
- `OPENCODE_V2_DELIVERY` / `AGENTD_STATE_AUTHORITY` render from the new values (default true, "1"/"0"). An extraEnv entry of the same name suppresses them, so there are no duplicate env names. The render fails on authority-on with V2 off.
- The controller has a new `--board-presence-v2` flag (default true, on the `registerEventbusFlagsInto` seam), threaded through the `SetupControllers` param to `WorkspaceReconciler.BoardPresenceV2Disabled`. When it is false, `LLMSAFESPACES_BOARD_PRESENCEV2=false` goes on the main container and the agentd sidecar. The chart renders the flag only when `board.presenceV2` is false.

### Chart defaults / dead keys
- `frontend.enabled: true`, `mcp.enabled: false`, `allowedOrigins: []`. `configmap-api.yaml` refuses to render when the frontend is enabled with no origins; `LLMSAFESPACES_SECURITY_ALLOWEDORIGINS` in extraEnv also satisfies the check. The tunnels sidecar is now 128Mi request / 256Mi limit.
- Removed `crds`, `kyverno`, `mcp.transport` from values.yaml, plus their docs (helm/README.md, docs/reference/helm-values.md, docs/operator/upgrading.md).
- Consumers of the new defaults:
  - The chart test helpers inject a synthetic origin unless the test sets `allowedOrigins` (the same pattern as the delivery pins).
  - `make helm-render` injects one too.
  - The kind installs (posture-gate, e2e-nightly, us-70, e2e-attachments, us2-kind, lifecycle-skew) set `--set frontend.enabled=false`, because none of them builds or loads a frontend image.

### Session-quota display
- `workspacesApi.getSessionQuota` and the new `SessionQuotaStrip` show "Sessions n/max · Workers n/max" at the top of each workspace's session list. It has a full state (with the server's reason) and a degraded state ("counts unavailable", never a silent 0). It refetches when the live session count changes and every 60s. Its cache key is `["session-quota", id]`, deliberately not under `["sessions", id]`, because SessionActivityProvider iterates that prefix as list data.

---

## Assumptions (Rule 7) and validation

1. **InstanceService reads are live after `Set`.** Verified: `Set` invalidates the cache (instance_service.go:221-225), and the `*_ChangeAppliesWithoutRestart` tests exercise it on both the router and the upload paths.
2. **The API cross-fills LEASEEVENTBUS from EVENTBUS, so rendering EVENTBUS_* alone arms every API leg.** Verified at config.go:1197-1208.
3. **agentd reads `LLMSAFESPACES_BOARD_PRESENCEV2` only in the agentd process.** Read sites: board_transport_v2.go:43, called from sessionstate wiring and pi turn-end. I did not prove which container hosts every caller in sidecar mode, so the env goes on BOTH the main and sidecar containers. That is safe because it is a non-secret bool.
4. **Running pods are not recreated on env drift.** No spec-hash or drift annotation exists in controller/internal/workspace (grep). So a `presenceV2` flip lands on pod (re)create, and the values.yaml comment says so.
5. **An empty `allowedOrigins` is safe API-side.** Verified: app.go:1290 keeps the empty default, and security.go only adds CORS headers (it never blocks same-origin requests). The render failure is a UX guard required by the AC, not a functional requirement.
6. **The upload headers are trusted only as far as the Basic-auth caller.** A tenant holding the workspace password could already write files directly, and the sidecar staging budget still bounds tmpfs. An old agentd ignores the headers and keeps 25 MiB / 5 min, so during version skew a raised cap can 413 at agentd.
7. **`helm lint` treats `fail` as INFO.** Verified: lint passed on main, with the delivery-pin failures shown as INFO. It is pinned by `TestChartDefaults_HelmLintPasses`.

---

## Key Decisions

- **The upload limits ride per-request headers rather than agentd env/bootstrap.** That gives one source of truth and live effect with no new settings-push plumbing. agentd bounds the values by the schema maxima, and a test pins schema == ceilings.
- **The kind workflows disable the frontend instead of building its image.** This keeps their component set unchanged. The posture gate therefore does NOT cover the new `frontend.enabled: true` default, and this is flagged in the PR. The V2/authority default flip IS exercised by the gate.
- **Kept the canary's own `LLMSAFESPACES_MAX_WORKSPACES_PER_USER` env.** It is the canary harness's expectation knob, not an API read. Only its docs were updated.
- **Out of scope / not done:** `board.quotaMaxWorkerSessions` (X8), `inferenceRelayURL` in the ops repos (it was never in the chart; the ops repos should drop it and `crds.install`), and the session-quota display in the SDKs/MCP.

---

## Blockers

None. Environment notes:
- The pod is arm64. I used the image Go 1.26.6 (arm64) with `GOTOOLCHAIN=go1.26.12+auto` (it fetched go1.26.12 linux/arm64), `GOWORK=off`, and helm 3.19.5 arm64 from `$MISE_DATA_DIR`.
- golangci-lint was not run locally (building v2.13.1 for arm64 was interrupted); CI runs it.
- memory.current stayed above 3.0e9 throughout, but it was dominated by page cache (anon about 0.5-0.9e9). I ran only targeted packages with `-p 1`.

---

## Tests Run

- Born-red, on an origin/main checkout with only the new tests: pkg/settings failed to build; 10 helm tests failed; the vitest SessionQuotaStrip and Sidebar.quota tests failed.
- Green:
  - `go test -p 1 ./pkg/settings/ ./pkg/agentd/`
  - `./api/internal/server/ ./api/internal/app/` (full)
  - `./api/internal/handlers/ -run 'Upload|Setting|Schema|Quota'`
  - `./cmd/workspace-agentd/ -run 'Upload|Staged|Staging'`
  - `controller ./ ./internal/workspace/` (full)
  - `go vet -tags envtest ./internal/controller/...`
  - `./helm/` (full)
  - `./scripts/`
- Frontend: `vitest src/components/session/ src/components/layout/Sidebar*` (14 files, 141 tests), `tsc --noEmit`, eslint on the changed files. `helm lint helm` passes.

---

## Review r0 response (salvage pass, tsk-noble-engine-squeals)

- **frontend-default-posture-gate:** the posture gate no longer opts the frontend out. It builds `frontend/Dockerfile` (context `frontend/`), loads it into kind, and installs the shipped `frontend.enabled: true` default with only environmental overrides: `frontend.image.{repository,tag,pullPolicy}` (image plumbing, the api/controller precedent) and `api.config.security.allowedOrigins[0]=https://posture-gate.invalid` (the chart ships it empty and refuses frontend-on without one; it names the install's own hostname). A new step, "Require the frontend Deployment rendered", fails if `llmsafespaces-frontend` is absent; Assert 1's `--all` wait then carries its Ready + stability verdict. `frontend.enabled=` is now on the install's ban list. Pins: `TestPostureGate_FrontendShippedDefaultInstalled` (new) and the updated install allowlist/golden. Both were red against the r0 workflow.
- **uploads-timeout-env-pin:** `TestUpload_EnvKnobsIgnored` now asserts the forwarded timeout as well. A mutation that re-reads `UPLOAD_TIMEOUT_MS` on the API hop fails it (`expected "300000", actual "2000"`).
- **CI reds on r0:** the `local` package failures were the two posture pins above plus `TestDemoScript_FrontendValuesOverride`, which pinned the old `frontend.enabled: false` default. That test now pins the new default and checks that `local/bootstrap.sh` opts out *before* its `HELM_EXTRA_ARGS` hook, so the demo's re-enable still wins. `local/bootstrap.sh` and `local/s5-overlay-validation.sh` build no frontend image and would otherwise fail the render, so both now pass `--set frontend.enabled=false`. The `Board suite` red (`TestSlotGate_BurstRearmWaveOnlyClaimsFreeSlots`, `pkg/board`) and the lifecycle-skew red (mise hit a GitHub API rate limit during the image build) are in code and infrastructure this PR does not touch.
- Rebased onto main `41e7e7634`. The worklog stays `NNNN_`; the post-rewrite hook's auto-renumber was reverted, per README-LLM.

## Next Steps

- Get the automated PR review to APPROVED, then stop (the orchestrator merges).
- Follow-up: drop `crds.install` and `inferenceRelayURL` from the ops-prod and talos-ops-prod overlays, and add `api.config.security.allowedOrigins` where an overlay relies on the old chart default.

---

## Files Modified

- pkg/settings/{registry.go,schema.go,schema_promoted_env_test.go}; pkg/agentd/types.go
- api/internal/server/{router.go,router_workspace_quota_test.go}
- api/internal/handlers/{uploads.go,proxy.go,uploads_test.go,uploads_settings_test.go}; api/internal/app/app.go
- cmd/workspace-agentd/{uploads.go,uploads_test.go,uploads_limits_test.go}
- controller/{main.go,main_eventbusflags_test.go}
- controller/internal/controller/{controller.go,setup_wiring_envtest_test.go,eventbuswiring/eventbus_wiring_envtest_test.go}
- controller/internal/workspace/{reconciler.go,agentd_sidecar.go,pod_builder.go,board_presence_env_test.go}
- helm/{values.yaml,README.md}
- helm/templates/{api-deployment.yaml,configmap-api.yaml,controller-deployment.yaml}
- helm/*_test.go: deploy_hygiene_chart_test.go (new); chart_test.go, chart_dbinit_test.go, chart_doc_boundary_test.go, networkpolicy_egress_allowlist_test.go, extra_env_test.go, and the agentd/opencode/pi delivery, sidecar, update-policy and upload-staging chart tests
- frontend/src/api/workspaces.ts; frontend/src/components/session/SessionQuotaStrip{.tsx,.test.tsx}; frontend/src/components/layout/{Sidebar.tsx,Sidebar.quota.test.tsx}
- local/{posture_gate_workflow_test.go,demo_script_test.go,bootstrap.sh,demo.sh,s5-overlay-validation.sh}
- Makefile; .github/workflows/{posture-gate,e2e-nightly,us-70-delivery-pool,e2e-attachments-single-container}.yml; scripts/{us2-kind-integration.sh,workspace-lifecycle-skew-e2e.sh}
- docs/api/rest.md, docs/architecture/threat-model.md, docs/operator/upgrading.md, docs/reference/helm-values.md, sdks/canary/TESTPLAN.md
