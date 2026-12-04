# Lease ladder v3 design — sensor consolidation (tsk-leisure-vocalist-folds)

## Scope

Design lane only (no product code): the v3 lease-ladder design (G1–G4, the 16-row stress matrix,
the sensor failure-mode table, the agentd presence publisher, the evolve-vs-rebuild ruling), the
red-team report, and the filings (issue cross-links, implementation-story plan).

## What was done

- Surveyed the live ladder end-to-end against `eb784d6f1` (post-#2130/#2129 main):
  `pkg/board/reconciler.go` (the RC1 decision loop, applyRenewTx, deliverLadderNudges),
  `pkg/board/liveness.go` (the seam contract), `api/internal/app/board_liveness.go` (the three
  evidence legs, the hub, #2130 reaction class), `board_busy_source.go`, `pkg/board/stage.go`
  (the heartbeat handler), the agentd folds (`sessionstate/authority.go`, `pi_board_turnend.go`,
  `board_transport_v2.go`), the flags (`PresenceV2`, `boardTransportV2`), and the specs
  (`seamless-lease-design.md`, `lease-evidence-core-{high,low}-level-design.md`).
- Root-evidence review: the v0.44.20 post-deploy probe report (the response channel's PASS chain
  vs the sensor-side live failures) plus issues #1847, #1906, #1974, #2043, #2044, #2047, #2121,
  #2124, #2127, #2128, #2129, #2130, #2131, #2132, #2133.
- Wrote `design/0073_2026-12-03_lease-ladder-v3.md`: G1's four authority classes (R1–R4) with
  bounds; G2's advisory demotion table; G3's `session_presence` publisher (states, freshness,
  ceilings, the ask deny bound, the channel heartbeat, store-native ordinals); G4's arm rulings
  (the charter eight + the surrounding machinery — busy-renew/cap DELETE, #2044 KEEP, #2043
  re-key/re-scope, #2128 DEMOTE-to-belt, reaction re-source, R3 re-nudge DELETE, no-evidence and
  dead-evidence KEEP, baselines/cursors DELETE); the 16-row stress matrix with the
  detection-latency budget; the sensor failure-mode table; the publisher stress-test; the
  evolve-vs-rebuild ruling (EVOLVE, with the rebuild trigger stated); the flag-gated rollout.
- Red-team pass (fresh-context adversarial reviewer session `velvet-brochure-mows`, findings at
  `reports/evidence/tsk-leisure-vocalist-folds/red-team-findings-v1.md`): first-draft verdict
  **FAIL** — 9 findings (F1 stale-freeze escalation undefined, F2 G1 falsified by lifecycle
  writes + the unbounded ask loop — both BLOCKER; F3 pi-harness anchoring false, F4
  wedge-on-tool-answer, F5 freshness vs frozen-cell, F6 two values for one knob, F7 gameable
  advance clock, F8 migration-seam false-wedge, F9 uncounted reaction orbit). All nine folded
  back into 0073 as one-rule amendments; the closure pass returned **CONFIRMATION VERDICT:
  PASS** (all findings closed, no new blockers) with four new-attack notes, also folded
  (row-2 terminal reconciled to stuck_turn, the due-mark harness-class filter, the
  escalation-backlog board_health pin, the soak false-positive metric). The report of record
  is `design/0074_2026-12-03_lease-ladder-v3-red-team.md`.
- Design review (AI reviewer, fresh context, session `quixotic-toolbar-reviews`):
  **DESIGN REVIEW VERDICT: APPROVED** — all four gated criteria MET (review of record at
  `reports/evidence/tsk-leisure-vocalist-folds/design-review-r1.md`), with three MINORs folded
  at `82dafefae`: the three missing §5 sensor rows, the §3.2 `harness` column, and the re-posted
  #1847/#1906 cross-links (the original comments had not persisted — a batch-call race; both
  re-posted and API-verified). The review also caught a genuinely lost edit: the §3.5
  harness-class filter (a parallel-edit race in `04fb061`) — re-applied and grep-verified.
- Filings: issue comments cross-linking the design on #1847, #1906, #2132; the
  implementation-story plan filed after the adversarial review passed — epic
  **epc-vibrant-garden-invokes** (project "Agent DX: reference patterns"): tsk-obscure-finch-wounds
  (publisher) → tsk-ethereal-frontier-hauls (engine consult) → tsk-distant-balcony-tints
  (demotions) → tsk-pristine-mosaic-puzzles (soak/flip), tsk-cozy-javelin-waits (pi journal,
  gated) — each carrying its design section and its born-red pin suite.

## Rejected alternatives (with reasons)

- **Rebuild the decision graph clean-sheet**: ruled out by the criteria table (§10 of the
  design) — the publisher is common to both paths, the pin suite is the regression asset, and
  every red-team answer was a bound or a rule, not a restructure. Trigger for reversal recorded.
- **Heartbeat-only renewal (no R4)**: false-wedges the mid-long-tool worker — the 2026-10-29
  live-fire, restated as the design's critical constraint and answered by the freshness-bounded
  deferral.
- **Presence on the workspace event bus**: rejected by the #2118 lesson — evidence must not ride
  a conditionally-open gate; the store is the channel (lease-evidence-core §2's ruling).
- **Keep the busy cap as the mid-turn bound**: the #2132 field run proved the derived map latches
  stale-true; the freshness bound + ceiling replaces the counter composition with one knob.
- **Shorten LeaseDuration for detection latency**: superseded by the measure-window decouple +
  the R1 response-quantum rule (the motionless-responder orbit compresses to ~35m without
  touching the lease's other duties — lease-evidence-core §3/§6 arithmetic extended).

## Evidence

- Field run: `reports/evidence/tsk-spherical-factory-generates/post-deploy-ladder-probes-v0.44.20.md`
- Design: `design/0073_2026-12-03_lease-ladder-v3.md`; red team: `design/0074_2026-12-03_lease-ladder-v3-red-team.md`
- This lane's board row: tsk-leisure-vocalist-folds (claim 0e4e9661…)

## Addendum — re-claim round (2026-12-04, salvage session)

The claim lapsed after the r1 fold; the story was re-claimed via the orchestrator's salvage
handoff and resumed at `180f19ddb`. The round-2 bot review of #2138 (2026-12-03T22:46Z, at
`180f19ddb`) confirmed every prior finding fixed and left exactly one open
(`design-review-r1-absent`): the review-of-record file cited above
(`reports/evidence/tsk-leisure-vocalist-folds/design-review-r1.md`) existed only untracked in the
workspace — it was never committed, so the APPROVED citation was unbacked at that head. This
round ships it verbatim (docs-only; the unrelated stray
`frontend/tests/e2e/_land-probe3.spec.ts` working-tree leftover is deliberately not included —
the r1 review itself flagged it as a do-not-ride-along). `make fmt-check` re-verified exit 0 at
this head. Remaining: review round 3 on the new head, orchestrator merge, then the story moves
to in_review with #2138 as evidence.
