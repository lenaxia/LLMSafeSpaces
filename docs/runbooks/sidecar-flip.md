# Runbook: agentd sidecar flip (design 0051, migration step 3)

**Owner:** platform operator
**Preconditions (all mandatory, in order):**

1. Release carrying steps 1–2 (`init-fs`, platform-init containers, sidecar boot phase, supervisor Command bypass + self-verify) + step 4 (factory `MinBaseVersion` floor) is deployed: controller, API, and the digest-pinned agentd delivery image move as ONE coordinate (`controller.agentdDelivery.image` — the Renovate-managed single coordinate).
2. The L3 kind suite (K1–K13) has passed once against the released artifacts, including:
   - **K10** resumed-legacy-PVC boot (the force-upgrade path),
   - **K3-secrets-env** and **K3-selftest**: a materialized env secret lands 0640 uid 2000 gid 1000 on the sidecar-only volume, and the check is shown to go red on a planted wrong mode (before this check, K3 accepted an unreadable/absent file),
   - **K11** sidecar-restart idempotency guard,
   - **K13** degraded-base boot (the 2026-08-25 incident-class regression),
   - **K15** legacy single-container PVC → sidecar flip and back (the 2026-12-27 canary class: PVC state written by uid 1000 must stay usable to the uid-2000 sidecar, and vice versa on rollback),
   - **K15-presence-opencode** and **K15-presence-pi** (the 2026-12-29 P0 class, #2688): after the flip, an opencode sidecar pod and a pi sidecar pod each get a real board story claimed on them, and the lane asserts against a real API + postgres that (a) the API received `POST /internal/v1/automation/board/presence` from THAT pod (`presence_channels.agentd_instance` = the pod name, beat within ~2 publish intervals, and still advancing a beat later), and (b) the claim's expired lease was handled BY THE LADDER, never by the `channel_down` freeze (no `presence_freeze` audit row). For opencode it must be RENEWED by a ladder arm (a live-worker deferral or an answered nudge) with no reclaim or wedge. The lane's opencode reaches a free model, so a real worker runs. pi has no model in this lane (its free models ride the inference relay), so its charter turn fails honestly, and the check only asserts that the ladder decided on worker evidence rather than freezing. Pod Ready, BootReady and `authority.routed` all stayed green during the 0.44.80 incident; this check is the one that goes red on it (recorded red run: agentd built from `v0.44.80` via the workflow's `agentd_ref` input). A flip PR that touches agentd's sidecar boot path runs the lane with its own agentd before merge.
3. Cluster ≥ 1.35 (native sidecars) — already the chart floor.
4. **S5 overlay validation green** (`local/s5-overlay-validation.yml`) — design 0053: the stripped base + both mandatory overlay pins are now the ONLY mode; the flip rides on S5.2 (launch→ready), S5.5 (resume cost), and S5.6 (gVisor runsc leg — design 0051's open item).
5. **US-70.1 deployed** (spawn-time env pull, #1164/design 0057) — the pre-70.1 sidecar boot deterministically lost env-class secrets (`pushInitialSpawnEnv` dialed the control socket before the workspace container existed); the pull closed that class.
6. **#1455 workflow-node gate:** http-node `{{secrets.*}}` refs resolve from the relocated secrets-env coordinate (fixed — agentd's `loadSecretsEnv` shares `secretsEnvPathFromEnv()`; pinned by `TestUS4B_Enabled_SidecarPathEnv` on the controller side and the agentd handler tests on the reader side). Script nodes in sidecar mode fail LOUD with `script_env_unavailable` (the honest interim) — executing script nodes in the workspace container (Option B on #1455) is still an open design decision and a **flip blocker for script-bearing workflows**: assess it against this checklist before the default flips.

**Flip:** set `controller.agentdSidecar.enabled: true` in the release values. New and recreated pods get the sidecar spec; existing running pods keep their old spec until restarted (D6.1 convergence).

**Board-presence checks (2026-12-29 P0, #2688):** pod Ready, `BootReady`, and the gate metrics all stay green while a workspace publishes no board presence. After the 0.44.80 re-flip, `sidecar_mode.go` started reseed and the watchdog but not the presence publisher. Every opencode sidecar went dark on the board, the API froze and then reaped the claims, and stories failed on strikes. The canary missed it because it ran no board work. The two checks below are therefore mandatory wherever this runbook says **presence check** or **lease check**. `<ws>` is the Workspace UUID; run the SQL against the platform Postgres.

- **Presence check (presence POSTs from the pod reach the API):** the agentd publisher POSTs `/internal/v1/automation/board/presence` with a channel beat every 30s. Confirm the row is fresh and was written by the NEW pod:

  ```sql
  SELECT last_beat_at, now() - last_beat_at AS age, agentd_instance, sessions_published
    FROM presence_channels WHERE workspace_id = '<ws>';
  ```

  To pass, `age` must be < 90s (the API's channel-stale bound), `last_beat_at` must be later than the new pod's start time, and `agentd_instance` must equal the new pod's hostname. A row left by the old pod is a FAIL, not a pass. In addition, the `agentd` container log must not contain `board presence publisher: automation deps unavailable`, and the API's `/debug/vars` `board_presence_channel_freezes_total` must not rise for this workspace (the API logs `board presence watchdog: channel down — claims frozen` with the workspace id).
- **Lease check (a claimed story's lease renews):** pick a story claimed by a worker in this workspace. Over at least two heartbeat intervals, both `last_heartbeat_at` and `lease_expires_at` must move forward:

  ```sql
  SELECT t.short_id, t.stage, t.last_heartbeat_at, t.lease_expires_at
    FROM tasks t JOIN projects p ON p.id = t.project_id
   WHERE p.target_workspace_id = '<ws>' AND t.claim_token IS NOT NULL AND NOT t.paused;
  ```

  If `lease_expires_at` advances while `last_heartbeat_at` stays still, that is the channel-down **freeze** (the API renewing in place on a dark channel), which is exactly the P0 shape. It is a FAIL.

**Board-workspace restart protocol (every restart of a workspace that runs board work: the canary, every batch wave, and any manual recycle):** a pod restart reclaims every in-flight claim on that workspace, and each reclaim costs one strike. A restart that comes back without presence also freezes the claims and then reaps them. Because of this, the orchestrator and the operator run each such restart as one sequence:

1. **Park (orchestrator, before the delete):** pause every board story targeting the workspace that is `in_progress` / `in_review` and not already paused, plus any story still holding an active lease, using `board_pause_story`. Record the exact set you paused. The orchestrator's `gate-markers/restart-park.py park` is the reference implementation, and its state file holds the parked set. A paused story holds no live lease, so the restart costs it nothing. Do not delete the pod until the park has completed and been recorded.
2. **Restart:** use a normal `kubectl delete pod` (see the canary step below).
3. **Confirm presence within 5 minutes of the new pod going Ready:** run the **presence check** above. **If presence is missing at +5 min, STOP:** hold every remaining workspace (no further deletes, no next wave) and either roll back (flip the value off and recreate this pod, see Rollback below) or keep the hold while you triage. Leave the parked stories parked. Do not unpark onto a dark channel.
4. **Unpark (orchestrator, only after the operator confirms presence):** resume exactly the recorded set (`restart-park.py unpark`). Never resume stories that were paused for other reasons. Also resume any projects that were paused for the restart.
5. **Confirm lease renewal:** once a resumed or newly claimed story is in flight again, run the **lease check** above. A failure here gets the same response as missing presence in step 3: hold the remaining workspaces, then roll back or triage.

**Rolling upgrade (canary → fleet):**

1. **Canary one Active workspace that runs board work.** An idle canary cannot show a presence break (the 2026-12-29 canary e845e1d1 was idle). The canary must have a board project targeting it, and during the canary window at least one board story must go through **claim → heartbeat → lease renewal** on the new pod. If no story is queued, create a small one. Run the **board-workspace restart protocol** above around the delete. `kubectl -n llmsafespaces delete pod <pod>` (NORMAL delete only — SIGTERM; never `--grace-period=0`, agentd's session-aware shutdown + SQLite WAL need the grace window). Verify:
   - new pod spec: `platform-init` first init, `agentd` last init with `restartPolicy: Always`, main `command[0]=/agentd/usr/local/bin/workspace-agentd`;
   - `BootReady=True` condition on the Workspace;
   - sidecar Ready, opencode session smoke (chat round-trip);
   - env-secrets/SSH key still land (cross-uid 0640 profile — K3's `secrets-env` mode);
   - **`statusz` `seam_routing.authority.routed=true`** (pod Ready alone is NOT sufficient — the 2026-12-27 canary reached Ready with the session authority disabled), and the `agentd` container log carries no `permission denied` on `/platform` or `/exchange`;
   - **board presence is beating from the NEW pod** (the 2026-12-29 P0: 0.44.80's opencode sidecar published no presence while every check above stayed green): `SELECT agentd_instance, now()-last_beat_at FROM presence_channels WHERE workspace_id='<ws>'` names the recreated pod with an age under ~60s, and the API log carries no `channel down — claims frozen` for the workspace;
   - `platform-init` / `platform-dirs` logs show `init-fs: state modes … errors=0`, with `refused=0` on the `platform` line (a non-zero `refused` there names an unexpected file, which was left untouched; investigate it). See the legacy-PVC migration below.
   - **presence POSTs from the canary pod reach the API**: the **presence check** passes within 5 minutes of Ready, with `agentd_instance` set to the canary pod's hostname;
   - **a claimed story's lease renews**: the **lease check** passes for a story that was claimed on the canary pod during the window. The canary is not complete until a story has gone through claim → heartbeat → lease renewal there. A lease that advances only through the channel-down freeze is a FAIL.
2. **Batch:** delete pods of Active workspaces in batches (≤25% per wave), same verification per wave. For every board-running workspace in a wave, run the **board-workspace restart protocol**: park first, confirm presence within 5 minutes per workspace, unpark only after that, then run the lease check. If any workspace's presence is missing, hold every remaining workspace and wave (or roll back) until it is resolved. Watch the stop-condition metrics — **any non-zero value STOPS the rollout** (page; it is a platform regression, not load):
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

**Rollback:** flip the value back off. Recreated pods converge to the single-container spec (`--supervise`); Secrets carry extra keys that legacy readers ignore; file relocations re-converge via reset()+re-materialize. Recreating a board-running workspace during rollback is also a board-workspace restart, so run the same protocol: park, presence check within 5 minutes, unpark, lease check.

**Step 5 — DONE (design 0053, #1156):** the baked agentd + entrypoints + legacy bash init path were deleted from `runtimes/base/Dockerfile` and `pod_builder.go` (the `overlayOn` branch); `MinBaseVersion` was deleted outright (no baked contract remains to floor). The rollback artifact is the LAST pre-strip base tag (kept pullable; content-versioned rows start at `bookworm@2026.08.0`).
