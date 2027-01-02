# 2026-12-21 — the session quota model (the owner's 2026-12-21 ruling)

## The ruling
75 top-level sessions (active AND archived counted, the
children/workers excluded — their own caps), 25 workers kept; the
dispatch EVICTS the oldest surplus worker (never blocks); the
reconciliation sweep enforces the quotas EVENTUALLY; the limits
surfaced in mcp/api/sdk/ux. 75/25 are the defaults —
admin-configurable.

## Shipped
- The board's sweep arm `rcQuotaEvictions`: every workspace over the
  workerCap converges (oldest-first, bounded bursts ≤10 per pass — the
  churn spread across sweeps); `SweepResult.QuotaEvictions` the
  surface.
- The dispatch eviction in claimOnce's fleet-locked window: at the cap
  the oldest surplus worker's claim releases, the task backlogs with
  the attempts PRESERVED (the eviction is the quota's, never the
  worker's failure — no failure-episode burn), the session archives
  (reason quota_eviction), and the audit event rides the claim tail's
  VARIADIC commitPublishing — one commit, both events, never a
  mid-flow commit closing the tx under the mint's writes (the
  "tx is closed" class the first draft shipped).
- The default 8 → 25 (the owner's number; the chart's workerCap too).
- The api's top-level quota at sessions/new: 75 top-level sessions
  (`parent_session_id IS NULL` — the children/workers excluded; active
  AND archived counted) refuse creation with the archived-counts
  message.
- `GET /workspaces/:id/session-quota`: BOTH caps with their live
  counts and the creation-disabled flag (the API leg of the surfacing
  ruling).
- The count error's surfacing (rule 3): a DB instability disables the
  gate for that request WITH the operator-facing warn (born-RED
  against the silent skip).
- The chart's quota knobs: `quotaMaxTopLevelSessions: 75`,
  `quotaMaxWorkerSessions: 25` + the env rendering + the render pins
  (the #2265 silent-no-op class's pin).

## The born-RED ledger (each verified first-hand, twice where noted)
- `DispatchEvictsOldestAtCap` — RED ("no claimable task in scope" at
  cap) against the hook removed; GREEN with the eviction (the audit
  event names the OLDEST claimed task, the failure burn absent — the
  failure_count 0 while the attempts reflect the claim history).
- `ReconciliationSweepConverges` — the cap LOWERED after the claims
  (the admin's dial-down — the drift outside the dispatch eviction's
  reach) → the sweep evicts exactly the surplus (3, never 4 — the
  burst bound is the SURPLUS, the at-cap room-making is the dispatch's
  alone); RED against the arm removed (the born-red state reproduced
  on the clean rebased tree).
- `TopLevelQuota_CountsArchived` + the count query's PG pin — the
  counting's WHERE (the child row excluded, the archived counted, the
  deleted gone) — born-RED each direction (the parent filter's
  removal, the archived-exclusion).

## The known-open (honest)
- The duplicate quota_eviction audit row: RESOLVED (the reviewer's
  forensics) — the second row is the synchronous session_archive audit
  event (the M1 archive's own audit: the payload's reason equals the
  archive's reason, the item_id the same task). The same arithmetic
  means a future dedupe of the perceived duplicate would DELETE the
  eviction's provenance event — the exact-count assert stays >= 1.
- The pending_input-last ordering pin + the >10 burst-bound pin:
  SHIPPED as the internal arm pins (TestQuotaEvictionArm_*) — the arm
  driven directly (the sweep's other arms re-stage the evicted rows
  mid-pass in the suite-shaped sweeps; the arm isolation was the fix).
- The MCP tools' quota block and the UX quota line: the API leg is
  this PR's payload; the MCP/SDK/UX surfaces ride the follow-up
  surfacing PR (the quota endpoint's payload is the contract).
- The sweep arm's archive assertion: the harness reconciler wired with
  the archiver seam; the arm's archive intents don't reach the
  recorder in the pin's environment yet (the census/workspace
  resolution's debugging) — the dispatch pin's archive assert covers
  the M1 seam's contract; the sweep arm's is the follow-up.
