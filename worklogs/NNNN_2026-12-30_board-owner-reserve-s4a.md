# Worklog: Design 0082 S4a, the human owner reserve

**Date:** 2026-12-30
**Session:** Implement design 0082 §11 S4a (`tsk-pristine-javelin-rockets`): a one-seat owner
reserve that only a human's own action may use (M2 `task_start`, M3 the manager pending exit),
so a release blocker a person starts does not wait 30-90 min behind the owner's workers.
Worktree `/workspace/wt-0082-s4a`, branch `feat/0082-s4a-owner-reserve`, from the S2 branch
(`feat/0082-s2-admission-controller` at `f565c5cf3`, PR #2723) because S4a builds on S2's
controller.
**Status:** PR open; CI pending.

---

## Objective

Ship the S4a scope of design 0082 exactly (§11): the `reserve` admission class; the actor
check (§4.5); `SKIP LOCKED` conversion back to `admitted` once usage drops below the cap; the
eviction "last" key; the `board.ownerReserve` setting. AC: §8.2.1 (the reserve half) and
§8.2.8 red → green.

---

## Work Completed

- **`pkg/board/admitctl_reserve.go`** (new): `board.ownerReserve` source seam (default 1,
  negative reads 0), the actor check `humanActed` (actor kind user on the REST surface; the
  agent and agent-manager surfaces, where workers delegate as the owner, never qualify),
  `convertReserveTx` (oldest seat-holding reserve row `FOR UPDATE SKIP LOCKED` → `admitted`
  while `in_use − reserve_in_use < C_O`, i.e. `in_use − 1 < C_O` for the one-seat default,
  with a `reserve_converted` audit event) and its sweep arm `rcReserveConversions` (owner
  try-lock).
- **`admitctl.go`**: the `hierarchical` policy value (design §7: hierarchical = flat + S3's
  fair share + S4a's reserve); the census counts reserve seats; `admitTx` lets a full owner
  level yield to the reserve for a request that carries one and returns class `reserve`;
  every allowed admission runs `convert_reserve` under the owner lock. M2/M3 adapters pass
  the reserve only when a human acted.
- **`engine.go`** (TaskStart): mints the decided class; the unlocked pre-flight skips its
  owner-cap refusal when the reserve may apply (Admit decides under the lock). The
  project/fleet re-check is unchanged, so `worker_slots` and the fleet still bind.
- **`stage.go`** (M3): the re-claim mints the decided class.
- **`quota_evict.go`**: the "reserve last" key now reads `IS NOT DISTINCT FROM 'reserve'`.
  S2's `= 'reserve'` is NULL for pre-000074 rows, and NULL sorts after `true` under ASC, so
  an older reserve worker was evicted before a NULL-class worker.
- **Health**: `admitted_in_use` counts reserve seats (design §4.2's invariant).
- **Setting** `board.ownerReserve` (int 0-8, default 1) and `hierarchical` in the policy enum
  (schema v26, canary twins); wired in `app.go`.

## Tests

`pkg/board/admitctl_reserve_0082_integration_test.go` (PG):

- §8.2.1 reserve half: the incident replay (cap 8, W1 holds 7 + empty 1-slot P_new, W2 holds
  1). Under `flat` the human is refused; under `hierarchical` the human `task_start` admits at
  once as `reserve`.
- §8.2.8: worker_slots binds; agent and agent-manager `task_start` refused; human takes the
  reserve; second human refused; no conversion while above the cap; the sweep converts at
  `in_use − 1 < C_O` with the audit event; the freed reserve serves the next human; an
  ordinary admission also converts; M3 from REST takes the reserve, and from agent-manager it
  degrades to backlog; `board.ownerReserve = 0` disables it.
- The eviction "last" key: a NULL-class worker goes before an older reserve worker; with only
  reserve workers left, the oldest is evicted (last, not exempt).

Red evidence: with the actor check forced off and the old ORDER BY, five of the six pins fail
(the size-0 pin is green by construction).

## Notes

- S3 (`tsk-lacy-bloom-snorts`) also adds `hierarchical` and bumps the schema to 26. Whichever
  lands second rebases: the enum, `ParseAdmissionPolicy`/`flatAdmission` and the schema
  version and description merge mechanically.
- `humanActed` treats only the REST surface as human. The external MCP surface is not
  counted: design §4.5 names "the REST/UI surface", and an MCP caller can be an agent.
