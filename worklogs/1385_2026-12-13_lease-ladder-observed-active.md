# The lease ladder's liveness model — platform-observed activity holds a claim (the 2026-12-12 failed-while-alive incident)

**Story:** tsk-tinted-turbine-masks. **Area:** `pkg/board` — `decideV3` (design 0073 lane 2's
presence consult), the nudge→wedge ladder's decision order. **Incident:** 2026-12-12, observed
twice — `tsk-fallow-pamphlet-pearls` and `tsk-sober-column-masks` both reached the `failed`
terminus (attempts exhaustion / lease-wedge verdict) while their workers were ALIVE, attached,
and streaming; both went on to land APPROVED, merged PRs (#2299, #2301 — manager
terminal-resolution notes carry the URLs).

## The incident, precisely

A pi worker deep in a review-remediation or long coding turn **cannot answer a board lease
nudge**: a pi session sees messages only at turn boundaries. The ladder's response channel
(`board_heartbeat`, the nudge's first move) is therefore unreachable mid-turn — not because
the worker is dead, but because it is **working**. The pre-fix `decideV3` read that
unanswerable silence as evidence-less silence:

1. The lease lapses; the victim's presence row is diagnostic-class (harness=`pi`, §3.4's
   scoping — the fold has no durable tool-event log, so the class was scoped to "diagnostics
   only" pending the §11 lane-5 journal).
2. `!f.row.Authority` short-circuits every R4 deferral AND the R3 ordinal arm, so the row
   falls to the **no-evidence floor** (`noEvidenceQuietDecision`): nudge, then — one measure
   window later, no heartbeat (impossible mid-turn), no ordinal answer (structurally
   impossible for a pi row) — the **wedge verdict**: `stage=failed`,
   `failure_count+1`, claim torn up, attempts climb toward exhaustion.
3. Meanwhile the platform's own observation says the session is streaming or tool-calling the
   whole time: the pi publisher re-publishes `state=mid_turn` with a fresh busy-age-anchored
   `turn_started_at` every 30s. The engine never consulted it as liveness.

The busy belt could not catch this class: its bounds (busy cap 3, the #2043 progress-lapse
suppression after 90m without a board advance — exactly a long turn's shape) were built for
the ADVISORY map, and the incident's turns outlived all of them. Root pattern: **the board's
liveness model measured heartbeat cadence, not platform-observed activity.**

## The fix — the platform-observed-active deferral

One arm in `decideV3` (ladder_v3.go), placed AFTER the R1 response channel and the R3
reaction rung, BEFORE the no-evidence floor:

```
if f.row != nil && !f.row.Authority && f.row.EffectiveState == PresenceStateMidTurn {
    // ceiling: turn older than MidTurnCeiling → stuck_turn owner question
    return v3Decision{kind: v3DecideDefer, source: RenewSourceObservedActive}
}
```

A diagnostic-class row whose FRESH mid_turn state attests the session is streaming or
tool-calling right now holds the claim: `defer` (renew-in-place, freeze-class, audited
`source=observed_active`, the S4 lease event carries the source), no nudge to a session that
cannot see one, no wedge on a worker the platform can see working. This is the same
observation the docs' liveness contract already names — "a session streaming or tool-calling
for an hour never trips" — finally honored by the engine for the harness class the campaign's
workers actually run on.

**The evidence is the row, held to the read model's own honesty bounds — both legs are
structurally un-latchable:**

- **The 5m freshness decay (§3.3).** `EffectiveState==mid_turn` is only reachable while the
  publisher keeps re-attesting (the POST is the attestation). A pi session that dies, is
  reaped, or whose agentd stops simply stops being re-published: the row decays to `unknown`,
  the arm stops firing, and the row takes today's no-evidence floor verbatim — nudge, then
  wedge. **The true-wedge class is untouched.**
- **The MidTurnCeiling (4h).** A turn older than the bound is the OWNER QUESTION
  (`stuck_turn`: pending_input, claim held, visible in board_health) — the same bound the
  authority R4 arm rides; the pi publisher's `turn_started_at` derives from the statusz busy
  age, which grows monotonically for a busy session, so a latched-busy row escalates too.
  Never a silent hold, never a silent kill.

**§3.4's scoping stands everywhere else** — the class earns exactly ONE consult: pi rows
still never answer R3 ordinals (`toolAnswered` filters on Authority), never drive due-marks
(§3.5's filter is untouched), never mint the dead-evidence reclaim. The superseded pin
(`TestV3Decide_PiRowsNeverCarryAuthority`) is rewritten as
`TestV3Decide_PiRowsNeverCarryOrdinalAuthority`, carrying the supersession note and the
still-true legs.

**The seam (the acceptance criterion): the reclaim decision path now distinguishes
session-activity evidence from heartbeat cadence in code** — `hbAfterNudge` (R1: the
response channel, heartbeat cadence, a worker that CAN answer) runs BEFORE the observed-active
arm, so the nudge UX for answerable workers is unchanged; the arm itself keys on
`f.row.EffectiveState == PresenceStateMidTurn` (the platform's activity observation) and names
its source `observed_active` in every audit row and lease event. A reviewer can point at both.

## The recorded decision: session-gone vs session-alive-silent (the charter's ask)

- **Session GONE (provably dead) — the fast path stays AUTHORITY-ONLY.** The dead-evidence
  reclaim (`ReclaimReasonDeadEvidence`) keys on an authority-class `dead` row, exactly as
  before. A diagnostic-class session has no dead state to publish (the pi fold derives from
  statusz, which has none; a reaped session simply leaves the snapshot): **"gone" for a pi
  session is observed as silence** — the row decays or was never published — which is the
  no-activity class the nudge→wedge ladder was built for. No fast path is minted for
  diagnostic rows (a pi `dead` row reads as untrusted shape and falls to the quiet arms —
  pinned in the unit table).
- **Session ALIVE but SILENT (idle, or an unknown/decayed row) — never the fast reclaim.**
  The ordinary ladder: nudge (deliverable — an idle session is woken by delivery), then
  heartbeat-or-wedge. The wedge for a silent-but-alive pi worker remains reachable exactly as
  today, bounded by the response channel: a worker that CAN answer keeps its claim by
  answering.
- **Session ALIVE and ACTIVE (fresh mid_turn) — never reclaimed for lease quiet.** The
  observed-active deferral holds the claim while the attestation holds; the 4h ceiling turns
  the unbounded case into the owner's question, not the machine's verdict.

## Tests (born-red, then green)

`pkg/board/ladder_v3_observed_active_unit_test.go` (hermetic truth table) and
`pkg/board/ladder_v3_observed_active_pins_test.go` (store-backed, the sweep + writes + audit):

- **OA1 (the incident, born-red):** fresh pi mid_turn row, NO heartbeat across the full wedge
  window (three lapses) → stays CLAIMED, `defer`/`source=observed_active`, lease held, no
  nudge, no wedge, no reclaim. Pre-fix: lapse 1 nudges, lapse 2 lands the wedge
  (`stage=failed`, claim torn up) — the exact production terminus, shown red.
- **OA1b (born-red):** sentinel armed while idle, THEN the session goes mid-turn — the wedge
  never lands while the attestation holds; the queued sentinel stays live for the turn
  boundary's response.
- **OA2 (born-red):** past MidTurnCeiling → `stuck_turn` owner question (claim held).
- **OA3 (CONTROL, green pre- and post-fix):** no activity for the window — no row at all, or
  a mid_turn row the publisher stopped re-publishing (decayed to unknown) — still nudges,
  still wedges, still lands `failed` exactly as today.
- **OA4 (green both):** an idle pi row is still nudged (alive-but-silent is never a
  deferral, never a fast reclaim), and the post-nudge heartbeat response still renews and
  clears the slot — the nudge UX for answerable workers, unchanged.

Plus the rewritten authority-scoping unit pin and the untouched matrix rows (all 16-row pins
re-run green; the full board unit + integration suites pass).
