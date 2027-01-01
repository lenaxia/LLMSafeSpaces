# Worklog: the workspace orchestrator pointer (part A)

Task `tsk-junior-henna-wounds`, 2026-12-30. PR #2726. Parts B+C (a gate
script's `send`, `disabledReason`) are in the stacked PR #2728.

## Goal

The owner decision (2026-12-29): every workspace has an orchestrator by
default. The design of record is `/workspace/orchestrator-lifecycle/01-design.md`,
as corrected on 2026-12-30: roles are per-workspace, so there is no
per-session persona. The pointer is the only per-session notion of "the
orchestrator".

## Decisions

1. **The pointer lives on the workspace row** (`workspaces.orchestrator_session_id`,
   migration 000077). A column holds one value, so "at most one" is
   structural. Every move is a compare-and-set. Values: `NULL` = a legacy
   workspace that hasn't been backfilled yet; `'pending'` = being
   provisioned (the column default, so it applies only to new rows); otherwise
   a harness session id.
2. **Provisioning and backfill ride the proxy state reconciler**, which runs
   every 60 s and only visits Active workspaces. Each workspace is claimed
   across replicas for 55 s with `ClaimReconcileTurn(ws+"/orchestrator")`,
   and the pass is serialized per workspace on each replica. Idle workspaces
   are never touched; workspace creation never blocks.
3. **Backfill ranking.** The candidate is the eligible session active in the
   last 24 h with the most messages, falling back to the most recently active.
   Plain recency would pick a `create_session` helper: those are top-level and
   carry no origin mark, and they are fresher than the orchestrator in
   091fa3f6. The story requires 091fa3f6's current orchestrator to win.
   Designation happens only when the workspace role is Orchestrator;
   otherwise a fresh session is provisioned.
4. **Guarded removal.** Delete and archive of the pointer session need
   `successor` (CAS, then remove) or `replace=fresh` (create, then CAS, then
   remove). Otherwise the call returns 409 `orchestrator_delete_needs_decision`.
   The bulk tools carry no decision, so the item is refused with its own
   class, `orchestrator_needs_decision`, which never reads as a transient
   `internal_error`.
5. **The cleanup guard fails closed.** `IsOrchestrator` answers true when
   the pointer can't be read. It is consulted by `DeleteSessionAuthorized`
   (every engine and retention delete), the board session archiver, the ghost
   reap and the read-path reap.
6. **Heal only on a definitive loss**: a durable tombstone, or the harness's
   typed by-key not-found, probed at most once every 10 minutes per
   workspace. An indeterminate probe never heals.
7. **Only the current orchestrator can move the role from inside the pod.**
   The pod route compares the plugin-injected caller with the pointer; an
   unidentified caller is refused. The owner moves it through REST.

## Assumptions

- An Active workspace has a bound harness, because the controller gates the
  pod on the bind, so provisioning never preempts the first-session harness
  picker.
- The built-in role seed is create-only, so existing installs keep the old
  §0 text of the Orchestrator role until an admin re-syncs it.

## Validation

- TLA+ `spec/tla/WorkspaceOrchestrator.tla`: 4,874 distinct states, and all
  6 NEGs fail as pinned (local lane run).
- Unit tests for the service; Postgres integration tests for the store
  (default, CAS, eligibility, backfill ranking including the
  nothing-active-today fallback, tombstone heal through the real store, cap
  exemption); handler, workflow, app and agentd tests; frontend dialog tests.
- After the ID1 merge (#2714), the provisioner births the row through the
  registry's `Create` with `created` evidence. `proxy_orchestrator_provision_test.go`
  drives a real converge through the real registry (mock DB) and fails when
  that `Create` is skipped or loses its evidence.

## Follow-up

- A "rotate orchestrator with a handoff" action for when its context fills
  (not in this story).
