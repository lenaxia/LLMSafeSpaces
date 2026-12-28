# Worklog: kind lanes pin the Workspace architecture default to the node arch (#2538 regression)

**Date:** 2026-12-27
**Session:** tsk-scenic-whistle-mines: e2e-nightly revival found a new red class introduced on 2026-12-27
**Status:** Complete

---

## Objective

The S4 probe dispatch 52139174435 (#2521 + #2568 + #2584) and main's own
scheduled run 52136024791 both failed. In both, test.sh Test 4 reported
"Workspace did not reach Active", every workspace pod was Pending with
NODE `<none>`, and the Workspace showed `Architecture: arm64`. Make the
kind lanes schedulable again without changing the production default.

---

## Work Completed

### Root cause
#2538 (merged 2026-12-27 04:55Z) moved the Workspace CRD's
`spec.architecture` `+kubebuilder:default` from amd64 to arm64 for the
Graviton node group. That default is the only place architecture is set
(`CreateWorkspaceRequest` has no such field), and the pod's nodeSelector
is `kubernetes.io/arch=<spec.architecture>`
(`controller/internal/workspace/pod_builder.go` `buildNodeSelector`).
The hosted runners' kind nodes are amd64, so no default workspace could
schedule. #2538 patched `posture-gate.yml` to set architecture explicitly
but left the other kind lanes unchanged.

### Fix
- `hack/kind-pin-workspace-arch.sh [context]` reads the node
  architecture and finds the CRD's v1 version index. It JSON-patches
  `…/properties/spec/properties/architecture/default` to the node arch
  and verifies the patch took.
  - It is idempotent.
  - It fails loudly if the schema no longer carries a default.
  - `helm upgrade` never re-applies `crds/`, so the patch survives the
    lanes' later upgrades.
- Wired after the helm install and before "Wait for rollout" in
  `e2e-nightly.yml`, `e2e-attachments-single-container.yml` and
  `us-70-delivery-pool.yml`, and after the install in
  `local/bootstrap.sh` (dev kind / `make demo`).

---

## Key Decisions

- **Lane-side adaptation, not a product change.** arm64 is the right
  production default. A single-arch kind cluster is the environment that
  differs, the same reasoning as #2538's own posture-gate edit. Whether
  the platform should derive the default from the cluster is an owner
  decision, filed as an issue.
- **Patch the installed CRD instead of adding `architecture: amd64` to
  every script.** API-created workspaces cannot carry an architecture at
  all, so a per-script field could never cover them.

---

## Blockers

None.

---

## Tests Run

- `go test ./local/ ./tests/ghaworkflows/`: PASS.
- `local/kind_arch_pin_test.go` executes the script against a fake
  kubectl serving the real `helm/crds/workspace.yaml`. It covers:
  - arm64→amd64 patch with the real schema path;
  - idempotence when the default already matches;
  - loud failure when the default is gone;
  - wiring order in all three workflows and bootstrap.sh.

---

## Next Steps

Re-run the e2e-nightly probe with this change included and confirm
test.sh Test 4 reaches Active.

---

## Files Modified

- `hack/kind-pin-workspace-arch.sh` (new)
- `local/kind_arch_pin_test.go` (new)
- `.github/workflows/e2e-nightly.yml`
- `.github/workflows/e2e-attachments-single-container.yml`
- `.github/workflows/us-70-delivery-pool.yml`
- `local/bootstrap.sh`
- `CHANGELOG.md`
- `worklogs/1528_2026-12-27_kind-pin-workspace-arch.md` (new)

---

## Addendum: review round 1

- **robustness, uncovered lanes.** Wired the pin into
  `local/s5-overlay-validation.sh` (after its chart install, before
  `apply_workspace`) and `scripts/us2-kind-integration.sh` (after its
  install). `scripts/workspace-lifecycle-skew-e2e.sh` is deliberately
  left unwired:
  - it installs the legacy Workspace CRD
    (`testdata/legacycrd/…`, `default: "amd64"`);
  - LC-K4 applies the current CRD only to an already-created workspace;
  - the lane stayed green after #2538 (run 52128435357, 15:13Z, about 10h
    after the 04:55Z merge).
  The pin now asserts the legacy CRD's amd64 default, so a switch to the
  current CRD forces the wiring.
- **test-integrity, guard branches.**
  - The fake kubectl now parses the JSON-patch body and applies each
    op's path with jq, and errors on a non-existent path.
  - `FAKE_PATCH_NOOP=1` models an apiserver that accepts the patch but
    does not apply it.
  - New tests:
    - `TestKindArchPin_GuardBranchesAreLoud`: ppc64le, a v2-only CRD,
      and a patch that did not take are each loud with rc≠0.
    - `TestKindArchPin_TargetsTheV1IndexNotSlotZero`: v1 sits behind a
      v1alpha1, so the patch must hit `/spec/versions/1/…`.
  - The arm64 test asserts the full path.
  - Revert demonstration (scratch, restored): with the index hard-coded
    to 0, the v1-index test goes red with
    "patch did not take (default='arm64')".
