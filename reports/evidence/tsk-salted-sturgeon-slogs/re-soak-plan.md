# Re-soak plan — the #2100 pattern on an ACTIVATED fleet (tsk-salted-sturgeon-slogs)

The first soak (`../tsk-pristine-mosaic-puzzles/`) failed its hard gate (M2:
one wedge — the soak worker's own row wedged through its declared user-wait,
issue #2203) and measured nothing else (M1/M3 vacuous: ZERO workspace
activation — the OnRefresh owner ruling holds workspaces back on platform
upgrades; the consult was correctly dark under the F8 coverage gate). This
re-soak re-runs the window with the F1 fix deployed AND the fleet activated.

## The gate before the window

- **The fix must be DEPLOYED** — forceRoll on unfixed code re-fails M2 on the
  same bug. Deployed means: v0.44.28 released (tag 8c1e5e6efd, release run
  47725218766), the ops bump merged (Flux deploys the HelmRelease), and the
  workspaces rolled.
- **AC (born-red pin) evidence**: PR #2204 — `TestPin_2203B_DeclaredWaitExpiredNudgeClockNeverWedges`
  and siblings A/C/D/E/F, born-red verified (red on the pre-fix tree, green
  on the fixed tree), full pkg/board integration suite green.

## The activation plan (the owner's recorded directive: FORCE ROLL)

Method: **forceRoll** — the owner's call, recorded at the lane-4 handoff:
ONCE, this fleet, only after the fix deploys. The lever (pinned before the
window opens so the roll is one clean action, not an exploration):

- `spec.agentdDelivery.forceRoll: true` on each Workspace CR (merge patch,
  works under ANY updatePolicy including the default OnRefresh): a
  desired-digest drift reconciles the pod IMMEDIATELY, drain bypassed — the
  operator setting it declares consent to cut in-flight turns
  (`agentd_update_policy.go`, the #1505 consent posture; the owner's
  recorded directive is the consent).
- **Level-triggered**: no-op without digest drift — the drift arrives with
  the .28 ops bump's new agentdDelivery digest.
- **Clear it back after the roll** (stale true = the NEXT digest bump also
  cuts sessions immediately) — the once-only discipline, mechanically
  enforced by the clear pass.
- The activation TIMELINE is recorded beside the counters (below): patch
  time, per-workspace roll completion, channel-fresh counts from
  `board_health.presence_channel` — the M1/M3 non-vacuousness depends on it.

## The window protocol

1. **Pre-window baseline**: counters snapshot on the .28 api pods
   (post-restart zeros — the r2 reset review's clean-baseline discipline).
2. **Activation**: the ops bump merges → Flux deploys (api pods restart on
   .28) → the forceRoll patches → the workspace pods roll onto the new
   agentd → the presence channels go FRESH per workspace → the v3 consult
   engages under the F8 coverage gate. Refresh `snapshots/pod-ips.txt` after
   the roll.
3. **Window start**: the snapshot AFTER activation completes (the
   HelmRelease upgrade timestamp or the first post-roll scrape — recorded
   with the activation timeline).
4. **The window**: one release cycle by the soak plan's definition; the
   deliberate early-close lever stays available to the orchestrator (record
   if used).
5. **Window end**: snapshot + `scripts/soak-review.sh review <start> <end>`
   (r2-hardened: per-pod counter-reset clamp+loud, the M2 hard-gate caveat,
   M3's nudge denominator + claim activity).

## The three metrics (the design's, unchanged)

1. **M1** — `board_due_marks_total{trigger=~"event|presence"}` share ≥ 90%:
   the presence leg needs the ACTIVATED fleet (the first soak's presence=0
   was the vacuity). Non-vacuous this time by construction.
2. **M2 — ZERO false-wedge escalations (the hard gate)**: the fix verified
   in production. Every soak-window wedge is triaged against the audit trail
   (workspace/task labels still fleet-global — finding F3, recorded as a
   caveat; the triage is per-event via the audit rows).
3. **M3** — the `stuck_turn` escalation rate (the false-positive meter),
   with the nudge denominator + claim activity context.

## The verdict and the gate it feeds

- PASS requires M2=0 with non-vacuous M1/M3 (activation recorded).
- The v1 retirement decision re-decides on this window's evidence (owner
  go/no-go, recorded in `v1-retirement-decision.md` here; the current record
  at the first soak's dir stands NO-GO/HOLD). Nothing deletes before a GO.

## Evidence layout (this dir)

- `f1-fix-evidence.md` — the fix + born-red verification (landed).
- `activation-timeline.md` — the forceRoll execution record (to land with the
  window open).
- `snapshots/` — window-start/end counter snapshots + pod-ips.
- `soak-review.md` — the three-metric verdict (the window's product).
- `v1-retirement-decision.md` — the re-decision on this window's evidence.
