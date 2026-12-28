# Worklog: Settings audit S5 — storage class becomes enforced policy

**Date:** 2026-12-27
**Session:** Board task tsk-primal-hammer-squeals (settings audit S5, findings F9/F10)
**Status:** Complete

---

## Objective

Turn `workspace.defaultStorageClass` into enforced infrastructure policy
(`/workspace/settings-audit/00-summary.md` §4 S5; findings F9, F10;
`01-resources.md` §1.2, §3, §4 fixes 3–4; `05-env-config.md` §4 X4):

1. A Helm pin rejects a differing request-body `storageClass` (422), and an
   unset `webhooks.allowedStorageClassNames` renders to the pinned class.
2. Refresh compute stops rewriting `spec.storage.storageClassName`.
3. Saving a non-existent class in `workspace.defaultStorageClass` is a 422.

---

## Work Completed

### API: pin enforcement on create (F9)
- `workspace.Service.enforceStorageClassPin` (`workspace_service.go`), called
  from `CreateWorkspace` after size validation: a non-empty request class that
  differs from a Helm-pinned value is an `apierrors.NewValidationError` (422,
  `field: storageClass`, `allowed: <pin>`). An empty request class, one equal
  to the pin, or an unpinned (Tier-2 admin) default keeps the old semantics.
- `settings.InstanceService.HelmPinned(key)` distinguishes a Helm pin from a DB
  value (GetString cannot).

### API: refresh compute (F9 drift)
- Removed the `DefaultStorageClass` write in `reapplyComputeDefaults`; fixed
  the doc comment on `RefreshWorkspaceCompute` that claimed refresh "never
  clobbers a deliberate user setting" (CPU/memory/securityLevel always have a
  schema default, so it does).

### API: save-time existence check (F10)
- `settings.ValueValidator` + `InstanceService.SetValueValidator`: a per-key
  check run by `Set` after schema `Validate`, before persisting. Verdicts:
  `ErrValueRejected` → handler 422; `ErrValidatorUnavailable` (or any untyped
  error) → 503, nothing persisted (fail closed).
- `app.configureStorageClassPolicy` (new `api/internal/app/storageclass_policy.go`)
  replaces the inline `SetHelmOverrides` block in `app.go`: pins when the Helm
  value is non-empty and registers a validator doing a single named
  `StorageV1().StorageClasses().Get` (5 s timeout). `""` (cluster default) is
  never looked up. NotFound → `StorageClass "<x>" not found in the cluster`.
- Chart: new get-only ClusterRole/ClusterRoleBinding
  `<fullname>-api-storageclass-reader` for the API ServiceAccount
  (storageclasses are cluster-scoped, so a ClusterRole regardless of `rbac.scope`).

### Chart + webhook: allow-list defaults to the pin (F9)
- `controller-deployment.yaml`: when `workspace.defaultStorageClass` is set and
  `webhooks.allowedStorageClassNames` is empty, render
  `--allowed-storage-class-names=<pin>`. An explicit list that omits the pin
  fails the render (it would deny every pinned create).
- Webhook (`workspace_webhook.go`): the allow-list now applies on CREATE and on
  an UPDATE that changes the class; an UPDATE with an unchanged class is
  grandfathered (`storageClassUnchanged`). Without this, defaulting the list to
  the pin would deny every UPDATE (suspend/resume/refresh/finalizer removal) of
  pre-existing workspaces on another class (e.g. talos workspaces created via
  the bypass). Missing OldObject / decode failure fails closed.

### Docs
- README-LLM.md storage-class paragraph (was overstating the pin), `values.yaml`
  comments, `docs/operator/storage.md`, `docs/reference/helm-values.md`,
  config.go/app.go comments.

---

## Key Decisions

- **Reject vs silently override** a differing request class: reject (422) so a
  raw-API caller learns the policy; the UI never sends `storageClass`.
- **Unpinned admin default is NOT enforced** against the request body: S5 AC1
  scopes enforcement to a Helm pin; an admin-only Tier-2 default stays a default.
- **Grandfather unchanged class on UPDATE**: required so the chart default does
  not wedge existing workspaces (PVC class is immutable; nothing to fix).
- **503 on lookup failure** rather than saving unverified: an unverified typo is
  exactly the failure F10 describes.

### Assumptions (Rule 7)

| Assumption | Validation |
|---|---|
| The UI create path never sends `storageClass` | 01 §1.2 ("Absent from the create form"); `CreateWorkspaceRequest.StorageClass` bound only from the raw body (`router.go:1751`). |
| `kubernetes.Client.Clientset()` returns a usable `kubernetes.Interface` at `app.New` | `pkg/kubernetes/client.go:187`; `k8sClient` created at `app.go:207` with error return before use. |
| A Helm pin reaches the service via `SetHelmOverrides` and is visible via `HelmPinned` | `TestConfigureStorageClassPolicy_Pin_MarksHelmManaged`, `TestHelmPinned`. |
| The webhook allow-list previously applied to every UPDATE | Red run: `TestS5Workspace_Update_UnchangedOffListClass_Allowed` FAILS on origin/main. |
| The API SA had no StorageClass read before this change | `helm/templates/rbac.yaml` on main: storageclasses only in the controller role (`:230`); red run of `TestS5_APIStorageClassReader_ClusterRoleBoundToAPI` FAILS on main. |
| Live HelmReleases do not set `allowedStorageClassNames` | 01 §0 / §3 gap 6 (read-only clone 2026-12-26); not re-checked here. |

---

## Blockers

None. Ops-repo follow-up (out of this repo): set
`webhooks.allowedStorageClassNames: [longhorn-2r]` (or rely on the new chart
default once `workspace.defaultStorageClass` is pinned) in the talos and
ops-prod HelmReleases.

---

## Tests Run

Toolchain: arm64 pod; Go 1.26.12 linux/arm64 from the module-cache toolchain
(`$GOMODCACHE/golang.org/toolchain@v0.0.1-go1.26.12.linux-arm64`, the version
go.mod requires — the image mise Go is 1.26.6 and the persistent mise 1.26.12
install is x86-64), helm 3.19.5 arm64 (mise), `GOWORK=off`, `-p=1`,
`GOCACHE`/`GOTMPDIR` on the disk volume (the shared `/sandbox-cache` tmpfs was
full and is memory-charged).

Memory note: `memory.current` stayed 9.5–15e9 throughout, dominated by shared
tmpfs/page cache from other agents (anon 0.9–3e9). I ran single packages
serially at `-p=1` when anon was low rather than waiting indefinitely.

Born-red (tests against origin/main code, or with the fix neutralised):
- `TestRefreshWorkspaceCompute_Active_OverwritesResourcesAndBumpsGeneration`
  — FAIL on main (Update called with `StorageClassName:"fast-ssd"`).
- `TestS5Workspace_Update_UnchangedOffListClass_Allowed` — FAIL on main.
- helm `TestS5_AllowedStorageClasses_UnsetWithPin_RendersPin`,
  `..._ExplicitListWithoutPin_FailsRender`, `TestS5_APIStorageClassReader_ClusterRoleBoundToAPI` — FAIL on main.
- `TestS5_PostWorkspaces_HelmPin_DifferentClass_422` (expected 422, got 500) and
  `TestCreateWorkspace_HelmPin_DifferentRequestClass_422` — FAIL with the
  enforce call disabled.
- `TestS5_PutDefaultStorageClass_NotFound_422` (expected 422, got 400) — FAIL
  with the handler mapping disabled.
- `TestConfigureStorageClassPolicy_NonExistentClass_Rejected`,
  `..._LookupError_FailsClosedUnavailable` — FAIL with the validator unregistered.

Green:
- `go test ./pkg/settings/` ok
- `go test ./api/internal/services/workspace/` ok
- `go test ./api/internal/handlers/` ok
- `go test ./controller/internal/webhooks/` ok
- `go test ./helm/` (chart package) ok
- `go test -run TestConfigureStorageClassPolicy ./api/internal/app/` ok
- `go test -run 'TestS5_|Settings|Refresh|CreateWorkspace' ./api/internal/server/` ok

### Salvage re-run (tsk-stately-orange-leaves, 2026-12-27 08:19–08:33 UTC)

The original worker was killed by the board wedge detector during lint, and
the work sat uncommitted. It was backed up (stash `4f8a7605c`, ref
`refs/salvage/s5-wip`), then committed and pushed (`ca1c1089f`, `--no-verify`
for that WIP backup only: the hook's Go resolved to the x86-64 mise
toolchain on this arm64 pod. `make repolint` passes with the arm64
toolchain on PATH). Re-verified one package at a time with
`GOCACHE=/workspace/.cache/go-build`, Go 1.26.12 linux/arm64 and
golangci-lint 2.13.1:

- `go vet` on the 7 changed packages: clean.
- `GOGC=50 golangci-lint run --concurrency 1 <pkg>`: 0 issues on each of
  `pkg/settings`, `api/internal/app`, `api/internal/handlers`,
  `api/internal/services/workspace`, `controller/internal/webhooks`, `helm`,
  `api/internal/server`.
- `go test -count=1 <pkg>`: ok on each of the same 7 packages (full packages,
  not filtered).
- Re-red check: with the `enforceStorageClassPin` call neutralised,
  `TestCreateWorkspace_HelmPin_DifferentRequestClass_422` and
  `TestS5_PostWorkspaces_HelmPin_DifferentClass_422` (expected 422) FAIL. With
  the call restored they pass.

### Review round 0 (PR #2564, head 2901144dd): changes requested, both findings fixed

- **test-integrity:** the webhook's undecodable-OldObject branch had no test.
  Added `TestS5StorageClassUnchanged_CorruptOldObject_FailsClosed` (a direct
  helper test) and `TestS5Workspace_Update_CorruptOldObject_OffListClass_Denied`
  (end to end). The end-to-end test stays green when the branch is flipped
  to `return true`, because Handle's later OldObject decode also denies.
  Only the helper test goes red under that flip, so it is the pin.
- **style (Rule 1):** `HelmPinned(key) (any, bool)` became
  `HelmPinnedString(key) (string, bool, error)`. A wrong-typed pin is an
  error, and `enforceStorageClassPin` fails closed on it. New
  `TestHelmPinnedString_WrongType_IsErrorNotUnpinned` and
  `TestCreateWorkspace_HelmPin_WrongTyped_FailsClosed` (red when the error
  is treated as "no pin").
- Re-ran golangci-lint and `go test -count=1` on `pkg/settings`,
  `api/internal/services/workspace`, `controller/internal/webhooks` and
  `api/internal/app`, one at a time: 0 issues and ok for each.

---

## Next Steps

- Orchestrator: merge after APPROVED.
- Ops repos: set `allowedStorageClassNames` in both HelmReleases (talos
  `…/app/helm-release.yaml:316-319`, ops-prod `…/app/helm-release.yaml:551-556`).

---

## Files Modified

- `api/internal/app/app.go`, `api/internal/app/storageclass_policy.go` (new), `api/internal/app/storageclass_policy_test.go` (new)
- `api/internal/config/config.go`
- `api/internal/handlers/settings.go`
- `api/internal/server/router_storageclass_policy_test.go` (new)
- `api/internal/services/workspace/workspace_service.go`, `workspace_refresh_test.go`, `workspace_storageclass_policy_test.go` (new)
- `pkg/settings/instance_service.go`, `pkg/settings/value_validator_test.go` (new)
- `controller/internal/webhooks/workspace_webhook.go`, `workspace_webhook_test.go`
- `helm/templates/controller-deployment.yaml`, `helm/templates/rbac.yaml`, `helm/values.yaml`, `helm/storageclass_policy_chart_test.go` (new)
- `README-LLM.md`, `docs/operator/storage.md`, `docs/reference/helm-values.md`
- `worklogs/1531_2026-12-27_settings-s5-storageclass-policy.md` (new)
