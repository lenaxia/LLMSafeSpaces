# Worklog: #2128 — the fresh-due-mark renewal guard (sub-second trailing-frame masking in applyRenewTx)

**Issue:** [#2128](https://github.com/lenaxia/LLMSafeSpaces/issues/2128) (probe B on deployed v0.44.20, the P1 residual R1 of the post-deploy ladder probes)
**Branch:** `fix/board-2128-fresh-due-mark-guard` (salvage handoff from a prior worker's worktree `/tmp/opencode/2128-dueMark-wt`, base ef8f7a85f; rebased onto 702abc09c pre-push)
**Evidence:** `reports/evidence/tsk-spherical-factory-generates/post-deploy-ladder-probes-v0.44.20.md` §2 + §5 R1

## What this lane is

The masking seam the #2100/#2130 family left open. Live evidence (probe B,
tsk-robust-harvest-slogs): park 05:23:13.2 (turn activity ended 0.65s prior)
→ due-mark 05:23:13.5 → the sweep RENEWED at 05:23:13.887 (+45m, no nudge).
The renewal's WHERE (`id + stage` only) carried no fresh-due-mark guard, and
the observation plane (~1s behind reality) still read the parking turn's
trailing frames as movement/busy liveness — so a due-mark 0.4s old was erased
by a `ladderRenew` and the park's nudge was deferred by a full lease window
(the 45m lapse path). Probe A missed the window by 5s of prior idleness and
nudged in 16.6s; the seam is the sub-second turn-end-to-sweep window.

## The fix (three layers, one predicate)

1. **The scan predicate** (`rc1Reclaims`): `dueMarkFresh` computed server-side
   in the sweep's now() clock domain — lease-due, sentinel-less
   (ConsumeTurnEnd only marks sentinel-less rows), stamp younger than
   `DueMarkObservationLag`.
2. **The decision arm** (the veto, same routing as the #2043 lapse and #2044
   cap arms): a fresh row's movement/busy evidence is zeroed before the
   renewal rung consults it; the row falls through to its ordinary quiet
   arms — the sentinel goes out in the SAME sweep, so a park whose trailing
   frames land inside the window is nudged well within one measure window
   (the born-red pin). Positional legs untouched (`EventsAfterNudge` is the
   ordinal answer, never lag-prone; `hbAfterNudge` and dead-evidence reclaim
   are row-clock facts).
3. **The WHERE belt** (`applyRenewTx`): the renewal write re-checks the
   predicate at write time under the row lock (the house no-lookup-then-write
   discipline). Exemptions: live sentinel (the reaction/heartbeat arms renew
   sentinel-carrying rows by design), NULL lease (the NULL-lease belt
   predates due-marks). A refusal writes nothing — no event, no counter.

**The knob:** `DueMarkObservationLag` (default 1s; helm
`board.dueMarkObservationLagMs`, env
`LLMSAFESPACES_BOARD_DUEMARKOBSERVATIONLAGMS`). Zero/negative DISABLES
(pre-#2128 behavior verbatim, the rollback lever) — the integration harness
and every hand-built EngineConfig ride zero; production arms the default
through the app wiring. Sub-second on purpose: the seam is sub-second.
**Observability:** `board_ladder_fresh_due_mark_guard_total` — the
counterfactual scrape, deliberately not a renewal label.

## Salvage repairs (this lane's second worker)

The prior worker's two commits survived (engine + pins; helm env knob), with
three losses found and repaired:

- `applyBoardEnvOverrides`' env read for `LLMSAFESPACES_BOARD_DUEMARKOBSERVATIONLAGMS`
  was missing (the corruption-era edit loss the handoff flagged — the knob
  landed in the struct/default/helm/R6 test but the env READER was gone;
  `TestBoardEnvOverrides_R6` red, now green).
- gofmt drift (comment indent in app.go; struct alignment in the internal pin).
- The internal pin's seed short_ids violated the phrase-id CHECK
  (`prj-due2128` → `prj-due-mark-guard-2128`).

## Verification

- **Pins** (`pkg/board/due_mark_2128_integration_test.go`): born-red 2128-A
  (trailing frames ⇒ NUDGE, not renewal; no renew event; measure-window
  lease scale), 2128-B (the busy leg), 2128-C (aged mark renews — a window,
  never a ban), 2128-D (quiet control), 2128-E (lag=0 byte-identical).
  `pkg/board/due_mark_2128_internal_test.go`: the WHERE belt at the primitive
  (fresh refused, aged passes, sentinel exempt, lag=0 byte-identical).
- **Local (dedicated PG 15 on :5448, no lane contention):** full
  `pkg/board -tags integration` suite green (62s) on the rebased head;
  `api/internal/app` green (50s); `api/internal/config` green; unit board
  green; `make fmt-check` clean; goimports clean; `go vet` clean; helm Go
  tests green. One `TestBusyBadge_RenewalBudgetChain` failure in a first
  full-suite run was established as the pre-existing 200ms-lease/read-latency
  flake: isolated ×5 green, base-commit full suite green, second full-suite
  run green — the badge read's own race, untouched by this diff.
- **Rebased onto current main** (702abc09c, after #2131/#2134/#2136 landed):
  CHANGELOG Unreleased conflict resolved (my entry newest-first); all suites
  re-run green on the rebased head.

## Non-goals honored

No `NudgeMeasureWindow`/`LeaseDuration` tuning; no busy-gate semantics
change (the busy TTL and budget rungs are pin 12's, untouched); no
observation-plane change (the lag is measured, not fixed here — the #2130
tool-class tightening is the complementary seam, already landed); no new
nudge routing (a fresh row's quiet arms are the ordinary arms).

## Coordination

Sibling lanes #2118 (app.go usagestream lane — my app.go diff is the
EngineConfig block only, trivial union), #2129 (stage.go delivery-time
stamp), #2130 (liveness.go tool-class reaction) — all landed; rebase clean,
suites re-run green on the union.
