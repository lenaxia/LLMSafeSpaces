# Runbook: park and drain outbox deliveries (design 0055 US-69.13)

**Owner:** platform operator
**Mechanical half:** `local/outbox-park.sh` (preflight / inflight / park / unpark — same procedure, committed)

The outbox always delivers through the pod's agentd delivery ledger; there is no delivery-mode switch to flip or roll back. Use this procedure when a workspace's in-flight deliveries must be held across a disruptive change (a platform upgrade that restarts agentd, a harness repair, a stranded-entry investigation) and then released.

**Procedure (ordered):**

1. **Check in-flight** — per workspace:
   `GET /api/v1/admin/authority/inflight/{workspaceId}` (or `local/outbox-park.sh preflight <ws>`).
   `inFlight` is the pod's unresolved ledger count (ledgered + admitted + stalled), read from statusz — same domain, no cross-store verify.
2. **Park if needed** — a non-zero count that will not drain before the change:
   `POST /api/v1/admin/authority/park {"workspaceId","reason"}` (or `... park <ws> <reason>`). Entries move to `parked` carrying the `mode_transition: <reason>` marker — held visible, no auto-retry.
3. **Make the change.**
4. **Unpark** — `POST /api/v1/admin/authority/unpark {"workspaceId","reason"}` (or `... unpark <ws>`) re-arms exactly the `mode_transition` parks to pending; the outbox delivers them through the ledger. **User-visible loss: none** — accepted prompts were parked with a reason, not dropped.
5. **Verify:**
   - `GET /api/v1/workspaces/{id}/contract-events` answers 200 and a canary send promotes through the contract stream (admitted → promoted), ledger queue depth visible in the snapshot;
   - the gates gauge `llmsafespaces_agentd_gate_duration_seconds` is scraped and non-zero on the pods (agentd :4098 PodMonitor).

**Triage (US-69.12 alerts — see [monitoring](../operator/monitoring.md#session-state-alert-triage)):**

| Alert | Meaning | Action |
|---|---|---|
| `LLMSafeSpacesSeqStalled` (critical) | seq stalled >5m with ledgered work pending — starvation or a wedged harness | Check CFS throttling / watchdog suppression; exec `curl :4097` GetSnapshot on the pod |
| `LLMSafespacesStalledEntries` (warning) | an admitted entry crossed the promotion deadline and the wake did not resolve it | `GetDeliveryStatus(entryId, attempt)`; if the transcript never landed, re-drive — or park with this runbook while the harness is repaired |
| `LLMSafespacesWakeFailures` (warning) | the stall-wake reseed is failing (opencode unreachable / store read errors) — stalled entries will not self-resolve | Fix the harness path first (agentd logs `stall wake failed`) |
