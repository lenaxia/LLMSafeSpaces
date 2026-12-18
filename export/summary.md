# LLMSafeSpaces #1724 — v0.38.0 deploy mass-session-kill: metrics evidence

**Collected:** 2026-10-18 ~07:10Z (read-only). **Query endpoint:** `vmsingle-victoria-metrics.monitoring.svc:8428` (vmsingle, not vmselect/vmstorage; reached via kubectl port-forward). **Windows:** incident `2026-10-17T05:30:00Z..06:30:00Z`, control `2026-10-17T04:00:00Z..05:00:00Z`, step 30s.

## 1. Metric discovery (real names)

llmsafespaces scrape targets: `job="llmsafespaces-api"` (pods llmsafespaces-api-*, container `api`) and `job="llmsafespaces-controller-metrics"` (pods llmsafespaces-controller-*, container `manager`). Workspace pods (`<uuid>-<hash>`, container `workspace` + init/sidecar `agentd`) expose **no metrics of their own** — no `agentd_*` family exists.

Session/stream/drain families that exist (with labels):
- `ws_state_active_sessions{workspace_id}` — api-side active sessions per workspace (the only session-count gauge; **no metric matching `*busy*` exists anywhere** — 3,708 names checked, 0 hits)
- `llmsafespaces_sse_broker_delivered_events_total{type,workspace_id}` — /event SSE broker
- `http_requests_total{path,method,status}` — route-level incl. `/api/v1/events`, `/api/v1/workspaces/{id}/session-events`, `.../contract-events`
- `llmsafespaces_usage_stream_gates{workspace_id}`, `llmsafespaces_contract_stream_upstreams{workspace_id}` — usagestream pipes
- `llmsafespaces_agent_reload_drain_timeouts_total` — drain
- `llmsafespaces_relay_draining{provider}` — drain (controller)
- `llmsafespaces_workspaces_suspended_total` — suspension; `llmsafespaces_workspace_phase_transitions_total{from_phase,to_phase}`
- `session_index_events_total{outcome}`, `session_index_reconcile_outcomes_total{outcome}`
- `llmsafespaces_secrets_delivery_{converged,divergent_total}{reason}`, `llmsafespaces_secrets_notify_total{outcome}`

**Absences (evidence in themselves):** no `*busy*` metric; no `agentd_*` metrics from workspace pods; `kube_pod_container_status_last_terminated_reason` has **0 series in both windows** (no container terminations at all); `kube_deployment_status_ready_replicas` not exposed by this kube-state-metrics (used status/spec replicas instead); no dedicated SSE connection-count gauge (connection health inferred from route counters + broker delivery counters); no org-status-flip metric beyond `workspaces_suspended_total`/phase transitions.

## 2. Timeline (incident window, all times UTC 2026-10-17)

| Time | Event |
|---|---|
| 05:30–05:46 | Steady state. Old api `5b4b78c8b9-jhmxs/-294wt` up=1; controller `ffd74dbc9-kgcrk`. 6 workspaces with `ws_state_active_sessions=1` (3645f4e1, 409041d6, 9efb2da1, d8bed486, dda717cb, ef1f847b). All drain/suspension counters zero & frozen. |
| 05:46:48 | RS `llmsafespaces-api-55957d9874` created (first roll). Its 2 pods live ~1 scrape (05:48:00–05:48:30) reporting gates=1 for 3645f4e1, then replaced. |
| 05:47:00–05:47:30 | Old api pods terminate (`up` last-seen 05:47:00 / 05:47:30). **Every api-side per-workspace series (sessions, gates, upstreams, sse_broker) ends at 05:47.** |
| 05:47:35 | RS `llmsafespaces-api-7578d4bf69`, `llmsafespaces-controller-6b5749bcf5`, `llmsafespaces-frontend-55798bcf75`, `relay-router-6b9c9dbc5b` created — the v0.38.0 roll (47 s after the first RS — two-step rollout). |
| 05:48:00 | `LLMSafeSpacesSecretsDeliveryDivergent` (critical) goes **pending for 8 workspaces fleet-wide** (3645f4e1, 409041d6, 8374fb35, 9efb2da1, b5297e8a, d8bed486, dda717cb, ef1f847b) — the new secrets revision push (#1726). |
| 05:48:30 | New api + controller pods up=1 for rest of window. |
| 05:49–05:52 | Session re-registration on new api is partial: d8bed486 (145/168 scrapes, 1→2), dda717cb (80/168, stays 1), 3645f4e1 only 8/168 scrapes; **409041d6, 9efb2da1, ef1f847b never re-register**. |
| 05:50–06:30 | `/api/v1/events` on new pod `q2lr2`: **0 new connections** in 40 min (replay endpoints `session-events`/`contract-events` get 8–12 calls — clients attempt replay; the persistent event stream is not re-established). `contract_stream_upstreams` for 3645f4e1 not re-established until 06:20 (33 min gap); `usage_stream_gates` for 9efb2da1 disappear 05:59, for dda717cb 06:12:30 while its session still shows active. |
| 06:03 | SecretsDeliveryDivergent **firing critical** for 4 (409041d6, b5297e8a, dda717cb, ef1f847b); dda717cb clears 06:12:30, b5297e8a 06:16:30. |
| 06:15:30–06:16 | The window's only suspension: 1× Active→Suspending (+Suspending→Suspended), `workspaces_running` 3→2 at 06:16 — 28 min after the roll, post-incident user/operator action (attribution VERDICT-PENDING). |

**Workspace pods never churned:** all 8 pods' `container_start_time_seconds` (both `agentd` and `workspace` containers) constant across 05:30–06:30 (delta=0); `kube_pod_container_status_restarts_total`=0 for every container both windows; `kube_pod_container_info` container_id stable; `workspaces_in_recovery`=0.

## 3. Hypothesis table

| Hypothesis | Predicted signal | Observed (numbers) | Verdict |
|---|---|---|---|
| **H1** API-roll severed /event + usagestream pipes; sessions wedged/died while pods lived | api pod replacement at ~05:47; workspace pods' start-times/restarts unchanged; session/stream series severed and not re-established; no drain counters | Old api up=1 until 05:47:00/05:47:30, new up from 05:48:30 (RS 55957d9874 05:46:48 → 7578d4bf69 05:47:35). All 8 workspace pods: start-time delta=0, restarts=0. 6 in-flight sessions (active_sessions=1 ×6) severed at 05:47; recovery: d8bed486 145/168 scrapes (1→2), dda717cb 80/168, 3645f4e1 8/168; **409041d6/9efb2da1/ef1f847b never**. /api/v1/events on new pod q2lr2: 0 new conns 05:50→06:30 vs replay endpoints 8–12 calls. usage gates gone: 9efb2da1@05:59, dda717cb@06:12:30 (session still active). contract upstream for 3645f4e1 re-established only 06:20. | **CONFIRMED** (mechanism: pipes severed at api roll; sessions lost/ wedged without pod churn) |
| **H2** org-suspension drain misfire (D20) | drain counters firing at ~05:47: suspended_total jump, drain timeouts, Active→Suspending spike | `workspaces_suspended_total`=0 flat on every api pod, both windows. `agent_reload_drain_timeouts_total`=0 (no movement) both windows. `relay_draining`=0. Old-pod phase counters frozen (Active→Suspending stays 20, Suspending→Suspended stays 20 through 05:47). First and only post-roll suspension: 1 event at 06:15:30, 28 min after roll. | **REFUTED** |
| **H3** health-restart storm | restarts / UID churn on workspace pods without deploy cause | restarts_total=0 all containers both windows; container_start_time_seconds delta=0 for all 8 workspace pods; container_id stable; last_terminated_reason: 0 series (absent); workspaces_in_recovery=0; only churn in window is the deploy's own api/controller/frontend/relay RS replacement. | **REFUTED** |

**VERDICT-PENDING (stated, not resolved):**
- Whether agentd-side sessions died or only the api's view dropped: no agentd-side metrics exist (absence above); #1722 (stuck-busy) and #1726 (zero agentd pull activity) corroborate the wedge but metrics alone cannot separate "session dead" from "session orphaned".
- Why the api deployment rolled twice 47 s apart (RS 55957d9874 → 7578d4bf69): consistent with a two-step Flux reconciliation, not provable from metrics.
- The 06:15:30 single suspension (user vs operator vs controller-initiated).

## 4. Task-3 kube state: stale-secrets workspaces (REPORT ONLY, read 2026-10-18 ~07:15Z)

Both Suspended; revision bookkeeping lives in `status.secretsDelivery` on the Workspace CR (the `workspace-pw-*` Secrets carry **no** revision annotations; data keys admin-token/agentdPassword/password):

| Workspace (stack) | phase | status.secretsDelivery.filesRev | spawnedRev | note |
|---|---|---|---|---|
| `ef1f847b-c6e1-48c1-b64f-018f205bbffe` (base, "slim-lake-76") | Suspended | `2:39f03574…:e3b0c442…` | **identical** | files == spawn; `e3b0c442…` = SHA-256 of empty — never applied any post-spawn revision (seq 2) |
| `409041d6-2c1f-4380-83ce-88fa8ffe53b3` (custom ws:s-b96de…-2026.08.0, "sharp-mesa-53") | Suspended | `1:70883800…:e3b0c442…` | **identical** | same pattern (seq 1) |

Converged comparators (same read): 3645f4e1 filesRev=77 (tail `55d3bb10…`), 8374fb35 filesRev=31 (tail `55d3bb10…`), d8bed486 filesRev=123 (tail `55d3bb10…`) — all converged workspaces share the current fleet payload tail `55d3bb10…` and their filesRev tail differs from their spawnedRev tail. The two stale workspaces remain at spawn-time, empty-payload revisions. Matches #1726's stale_seq wedge.

## 5. Files

All in `./export/`, one JSON per series, each containing the raw query result for BOTH windows (`incident_window`, `control_window`) plus the exact PromQL:

```
ALERTS_llmsafespaces.json                          kube_deployment_spec_replicas.json
container_start_time_seconds.json                  kube_deployment_status_replicas.json
http_requests_total_event_routes.json              kube_pod_container_info.json
kube_pod_container_status_restarts_total.json      kube_pod_container_status_last_terminated_reason.json
kube_pod_created.json                              kube_pod_start_time.json
kube_replicaset_created.json                       up_namespace.json
llmsafespaces_agent_reload_drain_timeouts_total.json
llmsafespaces_contract_stream_upstreams.json
llmsafespaces_metering_events_dropped_total.json
llmsafespaces_metering_events_failed_total.json
llmsafespaces_metering_events_recorded_total.json
llmsafespaces_relay_draining.json
llmsafespaces_secrets_delivery_converged.json
llmsafespaces_secrets_delivery_divergent_total.json
llmsafespaces_secrets_notify_total.json
llmsafespaces_sse_broker_delivered_events_total.json
llmsafespaces_usage_stream_gates.json
llmsafespaces_workspaces_in_recovery.json
llmsafespaces_workspaces_running.json
llmsafespaces_workspaces_suspended_total.json
llmsafespaces_workspace_controller_restarts_total.json
llmsafespaces_workspace_phase_transitions_total.json
session_index_events_total.json
session_index_reconcile_outcomes_total.json
ws_state_active_sessions.json
ws_state_is_session_deleted_fail_closed_total.json
summary.md
```

## 6. Raw PromQL (all run as query_range, step=30s, against vmsingle :8428)

```
kube_pod_container_status_restarts_total{namespace="llmsafespaces"}
kube_pod_created{namespace="llmsafespaces"}
kube_pod_start_time{namespace="llmsafespaces"}
container_start_time_seconds{namespace="llmsafespaces",container!="",container!="POD"}
kube_pod_container_status_last_terminated_reason{namespace="llmsafespaces"}
kube_pod_container_info{namespace="llmsafespaces"}
up{namespace="llmsafespaces"}
llmsafespaces_agent_reload_drain_timeouts_total
llmsafespaces_relay_draining
llmsafespaces_workspace_phase_transitions_total
session_index_events_total
session_index_reconcile_outcomes_total
http_requests_total{job="llmsafespaces-api",path=~"/api/v1/events|/api/v1/workspaces/\{id\}/contract-events|/api/v1/workspaces/\{id\}/session-events"}
llmsafespaces_sse_broker_delivered_events_total
llmsafespaces_usage_stream_gates
llmsafespaces_contract_stream_upstreams
llmsafespaces_metering_events_recorded_total
llmsafespaces_metering_events_dropped_total
llmsafespaces_metering_events_failed_total
llmsafespaces_workspaces_suspended_total
ws_state_active_sessions
ws_state_is_session_deleted_fail_closed_total
kube_deployment_status_replicas{namespace="llmsafespaces"}
kube_deployment_status_ready_replicas{namespace="llmsafespaces"}   # 0 series — metric not exposed
kube_deployment_spec_replicas{namespace="llmsafespaces"}
kube_replicaset_created{namespace="llmsafespaces"}
llmsafespaces_workspaces_running
llmsafespaces_workspaces_in_recovery
llmsafespaces_workspace_controller_restarts_total
ALERTS{alertgroup=~"llmsafespaces.*"}
llmsafespaces_secrets_delivery_divergent_total
llmsafespaces_secrets_delivery_converged
llmsafespaces_secrets_notify_total
```
