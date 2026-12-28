# Runbook: agentd sidecar flip (design 0051, migration step 3)

**Owner:** platform operator
**Preconditions (all mandatory, in order):**

1. Release carrying steps 1–2 (`init-fs`, platform-init containers, sidecar boot phase, supervisor Command bypass + self-verify) + step 4 (factory `MinBaseVersion` floor) is deployed: controller, API, and the digest-pinned agentd delivery image move as ONE coordinate (`controller.agentdDelivery.image` — the Renovate-managed single coordinate).
2. The L3 kind suite (K1–K13) has passed once against the released artifacts, including:
   - **K10** resumed-legacy-PVC boot (the force-upgrade path),
   - **K3-secrets-env** and **K3-selftest**: a materialized env secret lands 0640 uid 2000 gid 1000 on the sidecar-only volume, and the check is shown to go red on a planted wrong mode (before this check, K3 accepted an unreadable/absent file),
   - **K11** sidecar-restart idempotency guard,
   - **K13** degraded-base boot (the 2026-08-25 incident-class regression),
   - **K15** legacy single-container PVC → sidecar flip and back (the 2026-12-27 canary class: PVC state written by uid 1000 must stay usable to the uid-2000 sidecar, and vice versa on rollback).
3. Cluster ≥ 1.35 (native sidecars) — already the chart floor.
4. **S5 overlay validation green** (`local/s5-overlay-validation.yml`) — design 0053: the stripped base + both mandatory overlay pins are now the ONLY mode; the flip rides on S5.2 (launch→ready), S5.5 (resume cost), and S5.6 (gVisor runsc leg — design 0051's open item).
5. **US-70.1 deployed** (spawn-time env pull, #1164/design 0057) — the pre-70.1 sidecar boot deterministically lost env-class secrets (`pushInitialSpawnEnv` dialed the control socket before the workspace container existed); the pull closed that class.
6. **#1455 workflow-node gate:** http-node `{{secrets.*}}` refs resolve from the relocated secrets-env coordinate (fixed — agentd's `loadSecretsEnv` shares `secretsEnvPathFromEnv()`; pinned by `TestUS4B_Enabled_SidecarPathEnv` on the controller side and the agentd handler tests on the reader side). Script nodes in sidecar mode fail LOUD with `script_env_unavailable` (the honest interim) — executing script nodes in the workspace container (Option B on #1455) is still an open design decision and a **flip blocker for script-bearing workflows**: assess it against this checklist before the default flips.

**Flip:** set `controller.agentdSidecar.enabled: true` in the release values. New and recreated pods get the sidecar spec; existing running pods keep their old spec until restarted (D6.1 convergence).

**Rolling upgrade (canary → fleet):**

1. **Canary one Active workspace:** `kubectl -n llmsafespaces delete pod <pod>` (NORMAL delete only — SIGTERM; never `--grace-period=0`, agentd's session-aware shutdown + SQLite WAL need the grace window). Verify:
   - new pod spec: `platform-init` first init, `agentd` last init with `restartPolicy: Always`, main `command[0]=/agentd/usr/local/bin/workspace-agentd`;
   - `BootReady=True` condition on the Workspace;
   - sidecar Ready, opencode session smoke (chat round-trip);
   - env-secrets/SSH key still land (cross-uid 0640 profile — K3's `secrets-env` mode);
   - **`statusz` `seam_routing.authority.routed=true`** (pod Ready alone is NOT sufficient — the 2026-12-27 canary reached Ready with the session authority disabled), and the `agentd` container log carries no `permission denied` on `/platform` or `/exchange`;
   - `platform-init` / `platform-dirs` logs show `init-fs: state modes … errors=0`, with `refused=0` on the `platform` line (a non-zero `refused` there names an unexpected file, which was left untouched; investigate it). See the legacy-PVC migration below.
2. **Batch:** delete pods of Active workspaces in batches (≤25% per wave), same verification per wave. Watch the stop-condition metrics — **any non-zero value STOPS the rollout** (page; it is a platform regression, not load):
   - `llmsafespaces_workspace_platform_boot_failures_total`
   - `llmsafespaces_workspace_agentd_verify_failures_total`
   - `llmsafespaces_workspace_opencode_verify_failures_total`

   **CounterVec semantics (verified live, #1211 F4): these metrics are ABSENT from `/metrics` while failures are zero** — a Prometheus CounterVec emits nothing until its first increment. Absence is the healthy state, not a missing/rename. The positive health signals are `llmsafespaces_agentd_gate_duration_seconds{gate=…}` (count ≥ 1 = every gate passed) and `llmsafespaces_stalled_entries 0`.

   **Scrape method:** port-forward the controller's metrics port (`kubectl -n llmsafespaces port-forward deploy/llmsafespaces-controller 8080:8080`) — the controller image ships no wget/curl, so `kubectl exec … -- wget` is a false negative.
3. **Suspended workspaces:** do nothing. They regenerate the pod spec at resume — free upgrades, no action, no risk window. **Spot-resume caveat (#1211 F3):** a workspace idle longer than the auto-suspend timeout resumes, verifies, then re-suspends in ~a minute (Creating → OpencodeVerified → "idle timeout exceeded") — functionally correct, but refresh `status.lastActivityAt` first if you want a resumed workspace to stay up (the F2 drain used exactly this).
4. **Accepting force-upgrade semantics:** an in-flight session on a deleted pod is interrupted (~22s resume cost); PVCs retain all state; opencode.db replays via WAL.

**Legacy-PVC state migration (automatic, every boot, both modes):** every PVC on a cluster predates whichever mode its next pod runs in, so agentd's PVC state follows one cross-uid rule (`pkg/agentd/sharedmode`):

| Path | Owner | Dirs | Files |
|---|---|---|---|
| `platform/` and `platform/pi-delivery/` | the writer uid (1000 single-container / 2000 sidecar), gid 1000 | 0770 | — |
| `platform/` `seq-cursor`, `ledger.wal`, `session-subscriptions.json`, `last-restart-reason.json`, `pending-asks.json` (+ `.tmp`/`.compact` temps), `pi-delivery/<session>.jsonl` | the writer uid, gid 1000 | — | 0660 |
| `exchange/.opencode-board-{advances,workers,turnends}` (+ `.compact` temps) | the writer uid, gid 1000 | — | 0660 |

The repair works from this **exact allowlist** (`sharedmode.PlatformState` / `ExchangeState`). Any other name is refused and left untouched, an unlisted directory is never entered, and a credential-shaped name is refused even if listed. Credential-plane paths are never in scope and keep design 0051's modes: `/sandbox-cfg/password` 0600, `/sandbox-cfg/admin-token` 0400, `rt/secrets.json` and other `rt/*` credential outputs, `/agentd-secrets`, and relay mint-key material. None of them live on the PVC, and `TestCrossUIDBootMatrix_SharedModeNeverTouchesCredentialPlane` pins that their modes never change.

Writers create in-mode. The uid-1000 `platform-init` and the uid-2000 `platform-dirs` init (present in BOTH modes, in that order, before the sidecar) re-mode the entries their own uid owns: additive bits only, no chown, symlinks never followed, user payloads under `exchange/` untouched. It is idempotent, and failures are logged without being fatal (the authority degrades loudly instead of the pod failing Init). The credential boundary is unchanged. `platform/` is never mounted in a uid-1000 user-plane container in sidecar mode (design 0055 M2), `/sandbox-cfg/password` stays 0600 uid 1000, and the sidecar keeps its env credential channel (`AGENTD_SIDECAR_PASSWORD`, which the pi MCP stamp now uses too).

**Rollback:** flip the value back off. Recreated pods converge to the single-container spec (`--supervise`); Secrets carry extra keys that legacy readers ignore; file relocations re-converge via reset()+re-materialize.

**Step 5 — DONE (design 0053, #1156):** the baked agentd + entrypoints + legacy bash init path were deleted from `runtimes/base/Dockerfile` and `pod_builder.go` (the `overlayOn` branch); `MinBaseVersion` was deleted outright (no baked contract remains to floor). The rollback artifact is the LAST pre-strip base tag (kept pullable; content-versioned rows start at `bookworm@2026.08.0`).
