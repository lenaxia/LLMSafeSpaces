# Re-soak review — the three gates on the ACTIVATED fleet (tsk-salted-sturgeon-slogs)

Window: **2026-12-07T04:22:01Z → 05:19:52Z** (57m51s — the .29 ops-bump merge,
ops PR #2953, the window's administratively closed boundary; the window-end
snapshot landed 05:21:53Z, the closest recoverable state to the merge).
Activation method: **Rolling-via-GitOps** (the owner's GO on option a′, ops PR
#2952 — the strictly-safer substitute for the recorded forceRoll directive;
drain-aware #761, zero in-flight cuts). The full record:
`activation-timeline.md`.

## The instrument's rendering (scripts/soak-review.sh, r2-hardened)

```
!! pod 10.69.1.240 left the window (endpoint gone/renamed ...)
!! pod 10.69.8.45 left the window (endpoint gone/renamed ...)
!! pod 10.69.2.233 is new in this window (an api restart/rollout ...)
!! pod 10.69.8.106 is new in this window (an api restart/rollout ...)
!! 0 counter reset(s), 2 vanished, 2 new pod(s) — clamped metrics
   undercount any pre-restart segment
due_marks deltas: event=0 presence=0 sweep_lapse=0
M1  event|presence share: 0/0 = 0.0%  (target >= 90%)
M2  wedges delta=0 (v3 wedge arm: 0); escalations: stuck_turn=0
    stale_presence=0 (total 0); defers=0 (busy_belt=0)
    [COUNTER RESETS TOUCHED WEDGE-CLASS COUNTERS — a zero wedge delta over
    this window is undercount-prone, NOT a clean hard-gate verdict ...]
M3  stuck_turn escalation rate: 0/0 nudges = 0.0% (claim activity: 0 ...)
```

**The window is counter-reset-corrupted mid-flight**: an UNCOORDINATED chart
churn (Flux rolling main's new chart revision — v690 at 05:00:52Z, v691 at
05:02:32Z, from the .29-prep PRs #2210/#2211 already on main) restarted BOTH
api pods at **05:02:54Z** — 17 minutes BEFORE the .29 bump merge (05:19:52Z).
The pre-restart segment (04:22:01→05:02:54, the window's first 40m53s —
including 3f9f54e2's worker turn-end at ~04:24 and its in-window roll) is
unrecoverable from the counters (the successor pods carry post-start zeros;
the monitoring namespace is unreachable from workspace pods — the standing
direct-scrape posture). The r2 instrument semantics applied honestly:
vanished pods contribute 0, appeared pods their post-start values, LOUD, and
the M2 line carries the pre-registered caveat.

## M2 — the hard gate: zero FALSE-wedge escalations — the substance VERIFIED, the instrument degraded

The counter rendering above is undercount-prone by its own caveat — but the
gate's substance does not ride the counters alone. The first soak's single
hard-gate failure was **the wedge-through-a-declared-user-wait** (issue
#2203: the soak worker's own row, wedged 45 minutes into its declared wait).
The re-soak's M2 evidence, by class:

- **The reproduction — LIVE and SURVIVING**: this story's own row declared
  `board_wait{waitOn=user}` at **03:43:47Z** (the activation ask) and has sat
  in that wait through **1h38m+** of production: the pre-window sweeps (the
  old pods' nudge/heartbeat-lapse counters ticked), the window's full 57m51s,
  a mid-window api-pod restart (05:02:54Z), and the .29 boundary — **INTACT
  at every fresh read** (stage in_progress, `pending_input` kept, claim kept,
  attempts 1, no wedge, no failure overlay, no coupling resume; the freeze
  contract's both arms — nudge AND wedge — held). The first soak's failure
  landed at 45m; the re-soak's proof stands at 98m and holds. The exact
  defect chain (coupling destroys the wait → lease re-arms → silence verdict
  → wedge) is closed in production: the four write-belt guards (PR #2204,
  merged, deployed with v0.44.28) plus pins 2203-A–F (A/B/D born-red; C the no-regression control; E/F added in r1).
- **Every recoverable segment shows zero wedges**: the post-restart segment
  (05:02:54→05:21:53, both successor pods) — `board_ladder_wedges_total 0`;
  no v3 escalations, no defers (the fleet's board surface was quiet — see M3).
- **One PRE-WINDOW wedge** (01:42→04:22 gap, pod 10.69.8.45): recorded,
  unattributed — the wedge counters carry no workspace/task labels (the
  first soak's finding F3) and per-event triage needs the `board_events`
  audit rows, which require DB access no pod has. It is excluded from the
  window deltas by construction (the window-start zero point already carried
  it) and is NOT evidence against the fix (this story's wait — the only
  in-production declared wait — survived that same gap).

**Verdict: M2's observed record is zero false-wedge escalations, with the
fix's own class verified live in production — and the counter verdict
carrying the reset caveat (undercount-prone, not clean).** The gate's
substance passes; its instrument record is degraded, stated as such.

## M1 — the fast-path share: ACTIVATION real, COUNTERS lost

- **The activation — the first soak's vacuity — is CLOSED** (CR-durable,
  restart-independent): 3 of 4 active workspaces rolled onto the .28 agentd
  (60cd2e11 04:13:13Z via pod recreation; 08d4585f 04:12:52Z via the
  in-place #1746 overlay swap; **3f9f54e2 ~04:25 IN-WINDOW** — its worker's
  turn ended, the drain proceeded, the pod rolled with zero cuts). The
  fourth (the soak worker's own 7eaa3f1b) remains drain-deferred behind
  sibling sessions' turns (this workspace hosts the fleet's busiest session
  set — the roll lands at an all-idle boundary; the drain's zero-cut
  guarantee demonstrated on the soak worker itself). The 16 suspended
  workspaces need no roll (fresh pods get the current agentd by
  construction).
- **The presence-channel share counter is vacuous all the same** — not for
  the first soak's reason (zero activation) but because the mid-window
  restart ate the counter segment where 3f9f54e2's turn-end fired the
  event-driven due-marks, and the post-restart fleet's only claimed rows
  were this story's (frozen in the user-wait — by design, no ladder entries)
  and 3f9f54e2's (busy — no turn-end in the recoverable segment). The
  v3-consult engagement evidence (the presence beats re-arming claimed rows)
  rode the same lost counters. **M1 is non-vacuous in ACTIVATION, vacuous in
  MEASUREMENT.**

## M3 — the false-positive meter: no data (the same lost segment)

Zero stuck_turn escalations, zero nudges, zero defers in every recoverable
segment — the meter never engaged. The rate denominator (claim activity:
board-advancing turn-ends) is likewise 0 in the recoverable segment. Not
evidence of tuning — an empty instrument window, stated as such.

## The verdict

**PARTIAL — the fix's production verification ACHIEVED (Phase 1's purpose:
the #2203 class closed, live-proven); the three-metric window NOT
established** (M1/M3 vacuous on counters — the mid-window restart plus the
quiet post-restart fleet; M2 clean in every recoverable segment and live in
substance, but carrying the undercount caveat). This is not the first soak's
FAILED (a confirmed false wedge in-window); it is also not the pre-registered
PASS bar ("M2=0 with non-vacuous M1/M3").

The fleet the next window inherits: ACTIVATED (the channels publishing on
the rolled workspaces, the v3 consult engaging under the F8 gate), the
counters re-baselined on the .29 pods (v692's deploy), and the .29 agentd
(the pi stuck-busy + first-turn ordering fixes) rolling onto the fleet
drain-aware under the still-live Rolling key (the second roll event,
recorded in the timeline; the revert lands with this window's close).

The v1 retirement re-decision on this evidence: `v1-retirement-decision.md`.
