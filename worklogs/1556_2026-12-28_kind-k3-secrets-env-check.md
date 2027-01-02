# Worklog: K3's secrets-env check made real (debug container + red/green self-test)

**Date:** 2026-12-28
**Session:** follow-up to #2629. K3's secrets-env mode check passed without ever looking at the file.
**Status:** Complete (PR #2637)

## Finding (validated)
- K3 ran `kubectl exec -c agentd -- stat … /agentd-secrets/secrets-env`. The agentd image is `FROM scratch` (`cmd/workspace-agentd/Dockerfile`), so `stat` does not exist there. The `|| echo absent` fallback fired on every run, and K3 accepted `absent`. Runs 52208242321 and 52215845527 both logged `secrets-env=absent`.
- In this topology the API is off, so the boot batch is empty and the materializer never creates secrets-env. It is only appended when an env-class secret exists (`pkg/agentd/secrets/secrets.go` applyEnvSecret/applyAPIKey), so making the file exist is part of the check.

## Change
- K3-secrets-env:
  - An ephemeral debug container (the workspace image, uid 2000/gid 1000, restricted securityContext) mounts the real `agentd-secrets` volume, through `kubectl patch --subresource=ephemeralcontainers`.
  - The sidecar's own binary materializes a one-entry env-secret batch via `kubectl exec -c agentd`. That exec runs with the container's env (`LLMSAFESPACES_CROSS_UID_FILES=1`, `LLMSAFESPACES_SECRETS_ENV_PATH`), so the production profile applies.
  - The file must read exactly `640 2000 1000`.
- K3-selftest: on every run the same predicate must reject a planted 0644 and a removed file, then accept the re-materialized file.
- The block runs on the first pod just before K8 deletes it, because materialize resets the pod's materialized state.
- The predicate is unit-tested in `scripts/us2_kind_script_test.go`. Wrong uid and wrong gid can't be planted by a non-root container, so they are covered there.

## Verification
- L3 lane run 52227864069: K3-secrets-env `640 2000 1000`. K3-selftest: planted 0644 → `644 2000 1000` rejected; removed → `absent` rejected; re-materialized → accepted. K1–K15 + K15-rollback all PASS.
