# Worklog: Owner-user pod label (llmsafespaces.dev/owner-user), unspoofable

**Date:** 2026-12-27
**Session:** tsk-torrid-prospect-mines — stamp the human owner's UserID on workspace pods as the k8s MCP grant selector
**Status:** Complete

---

## Objective

Owner ruling 2026-12-27: the k8s MCP must reach ALL of the owner's workspaces and NONE of org members'. `llmsafespaces.dev/tenant` is the OrgID on org-attributed workspaces, so it cannot be the selector. Add `llmsafespaces.dev/owner-user = spec.owner.UserID`, prove it cannot be set or overridden by a tenant, and state the rollout behaviour for existing pods.

---

## Work Completed

### Controller: label constant + pod stamping
- `controller/internal/workspace/constants.go`: `LabelOwnerUser = "llmsafespaces.dev/owner-user"` next to `LabelTenant`; `ownerUserLabelValue(owner)` returns `owner.UserID` iff it is a valid label value, else `""` (label omitted). Deliberately NOT `sanitizeLabelValue` — that mapping is lossy (`:`/`/`/`@` → `_`, keeps the last 63 chars) so distinct IDs can collide; for an authorization selector, omit = fail closed.
- `pod_builder.go`: stamps the label into the closed literal label map.

### Controller: in-place backfill / drift restore
- `owner_user_label.go` `reconcileOwnerUserLabel`: in `handleActive`, after the pod is confirmed Running, a metadata merge-patch converges the label onto spec (adds if missing, overwrites drift, removes if the spec can't justify it). No-op (no write) when correct. Non-fatal on error (grant stays closed; retried next reconcile). Pod labels are mutable on a running pod; no container restart.

### Webhook: spec.owner immutability
- `controller/internal/webhooks/workspace_webhook.go` `validateOwnerImmutable` (step 7b): UPDATE that changes any part of `spec.owner` (re-parent, clear, claim an ownerless workspace, org switch/drop) is denied. CREATE passes; a missing OldObject on UPDATE skips (same as the harness bind-once check 7a).

### API: CRD label kept consistent
- `buildWorkspaceCRD` sets `llmsafespaces.dev/owner-user = userID` (authenticated caller) after merging user labels, like `tenant`/`user-id`.

### Spoof-path audit (documented in the PR body)
- Pod labels/annotations are closed literals in `buildPod`; nothing from Workspace metadata is copied. `applyAgentdSidecar` does not touch labels. No mutating webhook exists in the repo. RuntimeEnvironment has no label/template fields.
- `spec.owner` is written only by `buildWorkspaceCRD` from `authSvc.GetUserID(c)` (router) or the workflow owner (app.go). `CreateWorkspaceRequest` has no owner field. All API Update/Patch paths (suspend, restart, refresh, activate, dev-preview, harness bind, activity annotations, workflow activate) touch other fields.
- Tenants hold no Kubernetes API credential: `AutomountServiceAccountToken=false`, the only SA token is projected into the init container with audience `llmsafespace-api` (not the kube-apiserver audience) and the workspace SA has no RBAC binding.

---

## Key Decisions

- **Omit, not sanitize, invalid owner IDs** — collision resistance outranks always-present for a grant selector.
- **In-place backfill instead of recreate** — makes the MCP grant reach every existing workspace on the first Active reconcile after the controller upgrade, with no pod restart.
- **Webhook (not CRD CEL) for immutability** — Helm does not upgrade `crds/` on `helm upgrade`, so a CEL rule wouldn't reliably roll out; the webhook is `failurePolicy=Fail` and covered by unit tests.

### Finding (pre-existing, out of scope — flagged, not fixed)
- `spec.owner.orgID` is **not in the Workspace CRD schema** (`helm/crds/workspace.yaml`, `deploy/flux/crds/workspace.yaml` declare only `userID`), and v1 CRDs prune unknown fields. On a real apiserver the API's `OrgID` is dropped at persistence, so `llmsafespaces.dev/tenant` is in practice always the UserID and `org_suspend.go`'s `Spec.Owner.OrgID` check never fires. Not reproduced live (no envtest assets in this pod); inferred from the schema. The owner-user label is independent of this.

---

## Blockers

None.

---

## Tests Run

- `go test -timeout 1800s ./controller/internal/workspace/` — ok (incl. 14 new `TestOwnerUserLabel_*`; the 3 backfill tests verified RED with the handleActive hook commented out; `ActivePatchFailureIsNonFatal` verified RED under a delete-on-patch-failure mutation).
- `go test -timeout 600s ./controller/internal/webhooks/` — ok (6 new `TestOwnerImmutable_*`, 4 RED before the fix).
- `go test -timeout 900s ./api/internal/services/workspace/` — ok (4 new `TestOwnerUserLabel_*`, all RED before the fix — the CRD label was spoofable via request labels).
- `golangci-lint run --new-from-merge-base=origin/main` on the three packages — 0 issues.

---

## Next Steps

- k8s MCP selector story: select pods on `llmsafespaces.dev/owner-user=<owner UUID>`.
- Decide on the orgID CRD-schema finding (add `orgID` to both CRD schemas + upgrade note), separate story.

---

## Files Modified

- `controller/internal/workspace/constants.go`
- `controller/internal/workspace/pod_builder.go`
- `controller/internal/workspace/phase_active.go`
- `controller/internal/workspace/owner_user_label.go` (new)
- `controller/internal/workspace/owner_user_label_test.go` (new)
- `controller/internal/webhooks/workspace_webhook.go`
- `controller/internal/webhooks/workspace_owner_immutable_test.go` (new)
- `api/internal/services/workspace/workspace_service.go`
- `api/internal/services/workspace/owner_user_label_test.go` (new)
- `README-LLM.md`
- `worklogs/1505_2026-12-27_owner-user-pod-label.md` (new)
