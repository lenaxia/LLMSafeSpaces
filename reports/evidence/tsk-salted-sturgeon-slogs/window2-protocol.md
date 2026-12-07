# Window 2 protocol — the pre-registration (tsk-salted-sturgeon-slogs)

Recorded BEFORE the window opens (the pre-registration discipline — the close
criteria pinned ahead of the data). Window 1's record
(`soak-review.md`) closed PARTIAL: the fix's production verification ACHIEVED
(M2's substance live-proven), the three-metric window NOT established (M1/M3
vacuous on counters — the mid-window 05:02:54Z api restart ate the active
segment; the post-restart fleet's claimed rows were frozen/busy). The board
review's bounce demands exactly the missing half: **the three metrics
non-vacuous** (criterion 1's instrument bar).

## The window this protocol governs

The second window on the ACTIVATED fleet — the one the v1-retirement
re-decision's HOLD recommended ("HOLD one final cycle, on the now-activated
fleet; the next window's M1/M3 settles the instrument bar"). It inherits:

- The .29 agentd fleet (v692 rolled ~05:25Z; the pi stuck-busy +
  first-turn-ordering fixes — the very classes this story's drain record
  exercised).
- The re-baselined api counters (both pods at zero post-restart; no restarts
  pending — the only queued change, the Rolling revert, is values-only on the
  same chart and touches the controller deployment alone).
- The converged-or-converging workspaces (3 of 4 verified on `693efb64…`;
  7eaa3f1b's roll lands at its all-idle boundary — recorded in
  `activation-timeline.md`'s second-roll table when it does).

## The open conditions (all four, in order)

1. **The 7eaa3f1b roll lands** — its presence channel goes fresh (the M1/M3
   traffic source; verified via `board_health.presence_channel` — the
   `never_published` entry clearing).
2. **The convergence check** — all 4 active workspaces on the `.29` effective
   digest (`693efb64…`), fresh CR reads.
3. **The revert merge** (ops PR #2954, the once-only Rolling discipline — its
   recorded merge condition) + the Flux settle (~2m; the controller restart
   alone).
4. **The zero-point snapshot** on the current api pods
   (`snapshots/window2-start.txt`).

## The metrics (the design's, unchanged from the plan)

1. **M1** — `board_due_marks_total{trigger=~"event|presence"}` share ≥ 90%.
2. **M2 — ZERO false-wedge escalations** (the hard gate): every in-window
   wedge triaged against the audit trail (F3's label gap recorded as the
   standing caveat).
3. **M3** — the `stuck_turn` escalation rate with the nudge denominator +
   claim activity (`board_turn_advances_total`) as context.

## The non-vacuity bar (pinned before the window)

Non-vacuous means the instrument actually ENGAGED, all three:

- **due_marks deltas > 0** — the M1 denominator live (event + presence marks
  recorded, not 0/0).
- **nudges > 0** — M3's meter engaged (the ladder nudged a quiet claimed row
  and got responses).
- **claim activity > 0** — board-advancing turn-ends in the window.

## The traffic source (recorded honestly, as a limitation)

The fleet's board surface is otherwise quiet (the fact that made window 1's
post-restart segment vacuous): the window's M1/M3 traffic rides **this story's
own claimed row on the now-rolled workspace** — its turn-ends (event
due-marks), its quiet gaps (nudges), its responses (zero escalations) — plus
whatever fleet activity occurs organically. The single-row concentration is
recorded as the window's limitation, not hidden: it is the difference between
"the meter engaged" and "the meter swept a busy fleet", and the verdict will
say which.

## The close rule

Closed **administratively** (window 1's close was the .29 release boundary;
no release bounds this one) at:

1. **Instrument sufficiency** — the non-vacuity bar met (all three deltas
   live) with at least one full ladder cycle per arm (a nudge answered, a
   turn-end marked), AND
2. **Duration parity** — ≥ 57m51s (window 1's length), so the counter record
   is comparable, AND
3. **No mid-window api restart** — if one lands anyway (uncoordinated churn
   again), the r2 reset discipline applies loudly and the window re-opens on
   the re-baseline (the recorded history never overwritten, only extended).

The close boundary, the end snapshot, and the three-gate verdict land in
`soak-review.md` (window 1's record extended, not rewritten). The verdict
feeds the owner's v1-retirement decision — the GO/NO-GO ask (criterion 4) is
declared AFTER this window's evidence is in `v1-retirement-decision.md`; the
owner's word, not the worker's recommendation, is the recorded decision.
