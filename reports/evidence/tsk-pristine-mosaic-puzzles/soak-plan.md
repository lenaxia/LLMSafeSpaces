# Lane-4 soak plan — the #2100-pattern review (tsk-pristine-mosaic-puzzles)

Design 0073 §11 lane 4. The flip: PR #2187 (stacked on PR #2181). This file is the
review's plan and its running record; the review itself lands here when the release
cycle completes.

## The stages

| Stage | State | Evidence |
|---|---|---|
| Pre-flip baseline | CAPTURED 2026-12-06T03:37:30Z (v0.44.25, both flags dark) | `pre-flip-baseline.md` |
| Flip merged (demotions #2181, then flip #2187) | PENDING — orchestrator merges | this file + PR links |
| Release cut (v0.44.26+) | PENDING | tag + Release run |
| Ops-repo bump + Flux reconcile | PENDING | ops PR + HelmRelease revision |
| Per-workspace activation (pod refresh → channel fresh → v3) | PENDING | board_health presence_channel line |
| One release cycle of counters/board_health | PENDING | the review below |
| v1 retirement decision (owner gate) | PENDING | `v1-retirement-decision.md` |

## The three metrics (the review's verdict fields)

1. **`due_marks_total{trigger=event|presence}` share** — target ≥ 90% of ladder entries
   across BOTH API replicas over the soak window (scraped per-pod at /metrics; the
   monitoring namespace is unreachable from workspace pods, so direct pod scrapes are
   the counter surface — same discipline as the pre-flip baseline).
2. **False-wedge escalations** — target ZERO, the hard gate. A false-wedge is: a wedge
   verdict (`board_ladder_wedges_total` / the v3 wedge arm) on a row whose presence was
   fresh or mid_turn at verdict time (the #2132 class), or any mid-tool kill/nudge-loss
   on an actively-working session. Every soak-window wedge is triaged against
   `board_events` (the wedge audit rows) + `board_ladder_v3_defers_total{source}`
   (`busy_belt`/`mid_turn` writes prove the mid-tool protection held). Escalations must
   land as owner questions (audit row + board_health.pending_input_by_origin + the
   `board_ladder_v3_escalations_total` counter — never silent).
3. **`stuck_turn` escalation rate** — `board_ladder_v3_escalations_total{origin=
   "stuck_turn"}` over the window, nudge denominator primary (the
   escalations-per-nudge rate the review prints), with the window's claim
   activity as context (`board_turn_advances_total`, the board-advancing
   turn-ends — the claim-activity proxy) and the honest
   assessment: genuine deep work landing in owner questions is the DESIGNED posture
   (the F4 rule), so the rate is not pass/fail — it is the tuning signal for the
   advance-clock keying (R2) and the #2044 strike budget. Recorded with the window's
   claim count and each escalated row's disposition (kept waiting / nudged / released).

   Counter-reset discipline (review r2): the instrument checks per-pod per-metric
   monotonicity — an api pod restart mid-window (or the flip release's own restart
   between the baseline and the window start) is detected, the pod's delta clamped
   at the post-reset value, and reported LOUD with a hard-gate caveat on M2; for
   clean full-window numbers re-baseline (snapshot) after pod restarts.

## The soak window

One release cycle: from the flip release's HelmRelease upgrade timestamp to the NEXT
release's upgrade (the cadence is ~6–16h; the exact boundary timestamps recorded below
when the deploy lands). Snapshots: both API pods' /metrics + board_health at window
start and window end; deltas computed across both replicas.

## Post-soak gates (the AC order)

1. Counters/board_health reviewed, three metrics recorded → this dir.
2. Zero false-wedge escalations → the hard gate; any nonzero false-wedge = the soak
   fails loudly (no quiet pass).
3. v1 retirement decision recorded (owner go/no-go) BEFORE any v1 machinery is deleted →
   `v1-retirement-decision.md`.

## The v1 surface in question (for the retirement decision)

The v1 emission machinery: the board file artifacts (`.opencode-board-workers`,
`.opencode-board-advances`,`.opencode-board-turnends` — the dual-RW /exchange tails), the
v1 emission path behind `LLMSAFESPACES_BOARD_PRESENCEV2` (the agentd registry-gated
emission the #2100 fix demoted), and the registry's self-certification role. The
presenceV2 flag stays the kill-switch for the v2 store-native transport; the retirement
question is whether the v1 half (file artifacts + the ungated-emission rollback path)
gets deleted now, holds one more cycle, or stays as belt. The owner decides against the
soak evidence.
