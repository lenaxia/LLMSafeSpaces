# Lane-4 soak review — the #2100-pattern three-metric verdict (tsk-pristine-mosaic-puzzles)

## The window

- **START (primary):** 2026-12-06T18:42:36Z — HelmRelease v684 `lastDeployed`
  (chart 0.12.27+8463705c5e888, appVersion 0.44.26 — the flip release; ops #2947
  986ff5a9b the secondary).
- **END (primary):** 2026-12-06T22:32:51Z — HelmRelease v685 `lastDeployed`
  (chart 0.12.27+0733ef7ea35f, appVersion 0.44.27; ops #2950 0b9aa125a merged
  22:32:01Z the secondary). Duration **3h50m15s** — one release cycle by the
  plan's definition (the next release's upgrade is the boundary; the
  orchestrator fired .27 to close the window — the empirical .25→.26 cadence
  was ~24h, so this was a deliberate early close, recorded as such).
- **Snapshots:** `window-start` 18:47:35Z (both fresh post-restart .26 replicas
  at zero counters — the clean unclamped baseline per the r2 reset review);
  `window-end` 22:32:44Z (the same two pods, 7s before the v685 helm upgrade —
  the pre-restart scrape raced the roll to preserve the full window's deltas;
  both snapshots name the SAME pods, so the review diff carries no resets and
  no clamped segments). `scripts/soak-review.sh review window-start window-end`
  rendered the metrics below verbatim.

## The three metrics

**M1 — `due_marks_total{trigger=event|presence}` share: 3/7 = 42.9% (target ≥90% — NOT MET, causally vacuous).**
Deltas over the window: event=3, presence=0, sweep_lapse=4. The presence leg
never engaged: ZERO workspaces activated (board_health `presence_channel`
stayed `{never_published: 1}` all window; no `board_ladder_v3_*` series ever
appeared). Root cause — the activation leg's owner-ruled policy: agentd
updates apply `OnRefresh` (owner ruling 2026-10-19, `agentd_update_policy.go`)
— workspace pods never roll on platform upgrades, and no natural pod
recreation (suspend/resume, compute refresh) occurred in the 3.8h window. The
consult therefore stayed dark under the F8 coverage gate (correct behavior),
and every ladder entry came from the v2-era legs (event + sweep). The share
measures the pre-activation graph: 42.9% vs the pre-flip baseline's 17.5% (the
event leg strengthened) — but the ≥90% target describes the v3-on posture,
which was never exercised. M1 is NOT a failure of the flip's mechanics — it is
unmeasured-by-activation.

**M2 — false-wedge escalations: 1 wedge — THE HARD GATE FAILS (loudly, per the plan: no quiet pass).**
`board_ladder_wedges_total` delta=1 (pod 10.69.2.212), v3 wedge arm=0 (the
v2-era/belt graph produced it — the consult was dark). **The wedged row is
this story's own claim**, and the triage (pre-registered in the soak plan) is
CONFIRMED as a false wedge of a NEW class — the wedge-through-a-declared-wait:

- 19:25:38Z — the worker (this session) declared `board_wait{waitOn=user}` on
  the claim: the designed advance-or-declare exit for a time-gated soak (the
  alternative being a ~100-wake heartbeat-orbit over the window — the
  letter-without-substance anti-shape the #2044 metrics doc itself names). The
  row carried `pending_input=true`, `pending_origin=worker`, a documented
  waitReason, and the resolution contract.
- 19:34:50Z — the lease shown at the wait declaration lapsed. One further
  nudge dispatched (the nudge counter ticked 1→2 on pod .1.144) but **never
  delivered** — the worker's session received no message between 19:31 and
  22:32 (a delivered nudge to an idle session wakes it; no wake occurred).
- 20:10:58Z — the row hit the failure terminus: `stage=failed`,
  `pending_origin=escalated`, `attempts=1` (NOT attempts-exhausted — the
  wedge-verdict failure class), claim cleared.

The verdict's premise — a motionless/stuck responder — was FALSE: the row was
DECLARED waiting on a human, with the wait's freeze contract
("no nudge, no reclaim while a human is awaited") on record. The freeze held
only its nudge-suppression half (and even that partially: the dispatch
countered, the delivery suppressed); the wedge/verdict clock ran through the
wait. **The user-wait freeze contract is violated on the deployed .26 build —
a wedge arm that does not respect pending_input/user-waits.** This is the
soak's primary finding: it is exactly the interaction the design's red-team
worried about (deep work landing in owner questions) inverted — a DECLARED
owner-question landed in a wedge instead.

Attribution caveat, recorded honestly: `board_ladder_wedges_total` is
fleet-global across all workspaces' boards; this board held the only active
lease (board_health `active_leases`=1) and the only failure transition
observed is this row's (20:10:58, matching the counter's window) — the wedge
is attributed to this row; a foreign-board wedge concurrent in the same window
cannot be excluded from the counter but has no observed artifact.

**M3 — `stuck_turn` escalation rate: 0/3 nudges = 0.0% (vacuous — unmeasured, not clean).**
No `board_ladder_v3_escalations_total` series ever appeared (zero activation);
the nudge denominator=3 (the window's nudge dispatches — two answered cleanly
by this worker before the wait, one suppressed mid-wait); claim activity
`board_turn_advances_total`=0 (no stage transitions — this story was the only
claim and it was soaking). The false-positive meter never ran: the v3
escalation surface requires the consult, the consult requires fresh channels,
fresh channels require the agentd refresh, and the agentd refresh rode a
policy that did not fire in-window. Recorded as UNMEASURED.

## The window's ladder activity (context)

3 nudges, 2 answered heartbeat-clean by the worker (nudge contract satisfied
both times, lease extended — the response arm worked exactly as designed);
noadvance_cycles=1 (the ledger reset empirically by the worker's movement —
the observer-side reset semantics verified live, exactly as the #2044 metrics
doc specifies: the wedge-at-cap never threatened a genuinely-streaming
worker); 0 renewals credited (movement renewals are observer-side and do not
appear in the renewals counter), 0 spawn failures, 0 fresh-due-mark-guard
trips, 0 heartbeat-lapse. The pre-wait behavior of the flip build was CLEAN.

## The verdict

1. **The flip's infrastructure shipped and held**: the api tier flipped
   default-on cleanly (env verified on the pods), the F8 coverage gate held
   the consult dark for a never-published channel (no v3-on/publisher-off skew
   was possible), the counters rendered honestly, and every ACTIVE-row ladder
   interaction pre-wait behaved to spec (nudges answered, leases extended, the
   no-advance budget reset by real movement).
2. **The hard gate FAILED**: one false wedge — this story's own row, wedged
   through a declared user-wait (the wait-freeze contract violation). The soak
   fails loudly; the pass would have required zero.
3. **M1/M3 were vacuous** — the activation never happened; the metrics that
   matter need a window with live presence channels.
4. **Findings for the fix list** (the soak's product):
   - **F1 (blocker): the wait-freeze contract violation** — the wedge verdict
     path does not respect `pending_input`/user-waits. The parked row was
     reclaimed-as-wedged 45 minutes into a documented owner-wait. Fix: the
     wedge arm (and the first-sentinel verdict) must check the pending_input
     flag / the wait state, exactly as the nudge-suppression half already
     does.
   - **F2: the activation cadence** — `OnRefresh` (the owner ruling) means the
     v3 surface lights up only on natural pod recreation. A soak window
     shorter than the fleet's natural recreation cadence measures nothing.
     The owner decides: `forceRoll` for the re-soak (the operator escape
     hatch, consent-declared) or accept multi-day windows.
   - **F3: the wedge counter's attribution** — fleet-global counters make
     single-row triage inference-heavy; a workspace/task label on the
     wedge/escalation counters would make the M2 review direct.

## Disposition

The soak is recorded as **FAILED (the hard gate)** with F1 as the cause and
F2/F3 as the measurement caveats. The re-soak (post-F1 fix, with an
activation plan) is the path to the gates. The v1 retirement recommendation
follows in `v1-retirement-decision.md`.
