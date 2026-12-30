# NNNN — Board: waiting_reasons names the seat holders; starvation gauge and alert; API scrape path (design 0082 S1)

Story: tsk-feral-granary-dines. Design 0082 §11 S1 [INCIDENT]
(`design/0082_2026-12-29_board-admission-hierarchy.md`, PR #2715).
Incident 2026-12-29: `tsk-insular-teapot-tasks` waited 40+ min ready in a
new 1-slot project at 0/1, held by the per-owner claim cap (7 seats in
091fa3f6 + 1 in aacdc929 = 8/8), and the read named the counts but not
who held them.

## What changed

- **`waiting_reasons`** (`pkg/board/waiting_reasons.go`, `decorateTask` in
  `pause.go`): every gate that blocks a ready-shaped backlog row — all
  matching structural gates (not only the first), then `project_slots`
  (new; §1.6), the owner and instance caps (`concurrency_limit`, one entry
  each), `worker_cap`, `memory_guard`/`backpressure`. Details name the
  holders: `owner at 8/8: 091fa3f6 ×7, aacdc929 ×1 (…)`,
  `project at 1/1: tsk-…`, `workspace fleet 25/25: <project> ×N`.
- **`waiting_on` / `waiting_detail` unchanged** (wire compatibility,
  §4.8): `taskWaitingGate` is now the first entry of the same structural
  list, and the cap/fleet first-match is untouched. The fleet note reads
  the same predicate as before (`WorkspaceFleetCount`'s), now once per
  call instead of once per row; the owner census is cached per call too.
- **Metrics** (`pkg/board/admission_metrics.go`, refreshed after the
  drive in every sweep): `llmsafespaces_board_claims_in_flight{owner,
  workspace,project,class}` (class `legacy` until S2 records one) and
  `llmsafespaces_board_ready_starved_stories{workspace}` (ready by the
  drive's structural predicates, ready for longer than N = 15m, own
  project below `worker_slots`). Stale series are deleted.
- **Alert** `LLMSafeSpacesBoardReadyStoryStarved`: `max by (workspace)`
  of the gauge `> 0` for 5m.
- **Scrape path**: `helm/templates/vmservicescrape.yaml`
  (`monitoring.vmServiceScrape.api.enabled`, default off, independent of
  `monitoring.enabled`; refuses to render beside the API ServiceMonitor).

## Why prod does not scrape the API today (ops-prod at 41e98eb)

- `kubernetes/apps/llmsafespaces/llmsafespaces/app/helm-release.yaml`:
  `monitoring.enabled: false` — no ServiceMonitor, no PrometheusRule.
- `kubernetes/apps/monitoring/victoria-metrics-k8s-stack/app/helm-release.yaml`
  (chart 0.35.3): `prometheus-operator-crds` is not enabled (chart default
  false), so the `monitoring.coreos.com` CRDs the converter watches are
  most likely absent (the cilium HelmRelease notes the same on 2026-07-02).
  vmagent runs `selectAllByDefault: true`, so a VMServiceScrape anywhere is
  picked up.

## Evidence

- PG: `TestBoardSuite/TestPin_0082S1_WaitingReasons_ListsEveryGateWithHolders`
  (§8.2.13) and `TestPin_0082S1_IncidentReplay_StarvationAlert` (real sweeps,
  one per replayed minute; the gauge series equals the promtool fixture).
- promtool: the replay series fires the alert at 20m (N + 5m), not at 19m.
- Chart: `TestAPIVMServiceScrape_*`.
