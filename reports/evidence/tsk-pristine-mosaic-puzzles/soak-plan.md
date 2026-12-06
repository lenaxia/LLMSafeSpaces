# Lane-4 soak plan — the #2100-pattern review (tsk-pristine-mosaic-puzzles)

Design 0073 §11 lane 4. The flip: PR #2187 (stacked on PR #2181). This file is the
review's plan and its running record; the review itself lands here when the release
cycle completes.

## The stages

| Stage | State | Evidence |
|---|---|---|
| Pre-flip baseline | CAPTURED 2026-12-06T03:37:30Z (v0.44.25, both flags dark) | `pre-flip-baseline.md` |
| Flip merged (demotions #2181, then flip #2187) | DONE — #2181 then #2187 merged; release-blocker test fix 8463705c5 pushed to main (re-cut basis) | PR links + main tip 8463705c5 |
| Release cut (v0.44.26+) | DONE — v0.44.26 re-cut at 8463705c5; authoritative Release run 47681406721 SUCCESS 2026-12-06T18:19 (30m; gh release + all images + chart 0.12.27+8463705c5e888 + SBOMs; the npm-SDK leg failed non-blocking on an expired NPM_TOKEN, #1918 class) | run 47681406721 + gh release v0.44.26 |
| Ops-repo bump + Flux reconcile | DONE — ops PR #2947 (semver 114e007b + digest pins d13a0df9, pins verified against the run's merge-job canonical prints) merged as 986ff5a9b at 2026-12-06T18:39:40Z; Flux upgraded HelmRelease v682→v684 (v684 lastDeployed **2026-12-06T18:42:36Z** = the soak window start); api pods 5d5ff5b44b-{85xtv 10.69.1.144, tm7gh 10.69.2.212} on api:0.44.26 with `LLMSAFESPACES_BOARD_LADDERV3=true` + `LLMSAFESPACES_BOARD_PRESENCEV2=true` verified via pod env | ops 986ff5a9b + HelmRelease history v684 |
| Per-workspace activation (pod refresh → channel fresh → v3) | DID NOT OCCUR in-window — OnRefresh (owner ruling 2026-10-19): no natural pod recreation in 3h50m; `presence_channel{never_published:1}` all window; the consult correctly dark (F8) | soak-review.md M1/M3 causality |
| One release cycle of counters/board_health | DONE — window 18:42:36Z → 22:32:51Z (HelmRelease v684 → v685, ops #2950 0b9aa125a); review rendered from the same-pod snapshot pair (no resets, no clamps) | `soak-review.md` + `snapshots/window-{start,end}.txt` |
| v1 retirement decision (owner gate) | RECORDED — NO-GO recommendation (HOLD, re-decide after a clean re-soak); the owner's ratification slot open in the file; nothing deleted before a GO | `v1-retirement-decision.md` |

**Soak verdict: FAILED (the hard gate)** — one false wedge: this story's own
claim wedged through the declared user-wait at 20:10:58Z (finding F1: the
wedge arm does not respect pending_input/user-waits — the nudge-suppression
half of the freeze held, the verdict clock did not). M1 42.9% / M3 0% both
vacuous on zero activation. Full record: `soak-review.md`.

## Running record

- **2026-12-06T18:47:35Z (window start state):** board_health: active lease this story
  (marble-javelin-stencils, renewed via the 18:45 lease-nudge heartbeat response —
  note: the .25→.26 transition ran mid-soak); `pending_input_by_origin{escalated:1}` is
  the pre-existing tsk-cozy-javelin-waits lane-5 attempts-exhausted row (NOT a wedge);
  `event_channel.never_folded: true` (the lane-0 honest render, last_fold_age null);
  `presence_channel.never_published: 1`. Pre-flip observation for the record: during the
  .25-era watch the claimant session's continuous MCP-streaming activity did NOT extend
  the lease between sweeps (lease_expires_at static 18:22:25 through 44m of work; renewed
  only at the sweep boundary and via the nudge-response heartbeat) — the exact
  sensor-blindspot class (movement/emission gap for a top-level MCP session) the v3
  publisher's ground-truth mid_turn state is designed to close; the .26 roll is the fix
  under test.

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

**Wake 1 (19:29Z) — the activation leg's actual mechanism (owner-ruled, by design):**
the controller (rolled ~19:01) reconciled the workspaces and staged the new
pins — my Workspace CR now carries `agentdPendingDigest:
sha256:9c66b472…` (the .26 pin) against effective `6c0fe40c…` (.25). The
policy is `OnRefresh` (`controller/internal/workspace/agentd_update_policy.go`,
owner ruling 2026-10-19: workspace pods must NOT roll on platform upgrades —
the user owns when their sessions are interrupted; the digest applies at the
next natural pod recreation: suspend/resume, compute refresh). So the
per-workspace activation rides the fleet's natural recreation cadence
(auto-suspend idle timeout 8h; user resumes), NOT a proactive roll. The soak
review must therefore carry the activation timeline next to the counters:
the presence leg and the v3 series light up per-workspace as pods recreate,
and M1's share is interpreted against the activated fraction of the window.
The escape hatch exists (`forceRoll` — operator-declared consent to cut
in-flight turns) and is an OWNER decision, not the soak worker's; surfaced
to the orchestrator. Counters at this wake: pod .1.144 sweep_lapse=1,
noadvance_cycles=1, nudges=1 (my row's first nudge cycle — answered, no
wedge); pod .2.212 due_marks{event}=1. No v3 series yet (coverage gate dark,
correct). No new release — window still open.

**Window OPEN — boundaries (recorded 2026-12-06):**
- START (primary): HelmRelease v684 `lastDeployed` **2026-12-06T18:42:36Z** (chart
  0.12.27+8463705c5e888, appVersion 0.44.26, configDigest 9bbf597f).
- Secondary: ops #2947 merge `986ff5a9b` at 18:39:40Z.
- Window-start snapshot: `snapshots/window-start.txt` @ 18:47:35Z — both fresh
  post-restart replicas (`5d5ff5b44b` 10.69.1.144 / 10.69.2.212) at zero counters: the
  clean unclamped full-window baseline (pod-ips.txt refreshed). board_health @ open:
  `presence_channel {never_published: 1}` (no workspace channel yet), `event_channel
  {never_folded: true, stale_claims: 1}`, pending_input_by_origin {escalated: 1} (the
  pre-existing lane-5 attempts-exhausted row — not a wedge).
- END: the NEXT release's HelmRelease upgrade (or a full release-cycle elapse if no
  release fires); snapshot + review then.

**Activation state @ 18:58Z (turn-end record):** api tier flipped and verified
(`LLMSAFESPACES_BOARD_LADDERV3=true` + `BOARD_PRESENCEV2=true` on pod 5d5ff5b44b-85xtv);
workspace tier NOT yet rolled — all four workspace pods (incl. this session's,
7eaa3f1b…-9efecd21) still run the v0.44.25 agentd/opencode digests (6c0fe40c…/
f336a3d6…); no v3 counter series on the api pods yet (expected — no fresh channel
exists, so the coverage gate holds the consult dark and no presence-driven events have
fired). Next wake: check the workspace roll (controller's own cadence), then
`presence_channel.channels[]` populating + `never_published → 0`.

**Pre-registered for M2/M3 triage (the worker-behavior note):** the soak story's own
claim (this session) is expected to ride the R1 ladder during the window — turn-ends
between wakes mean lease lapses → nudges → heartbeat responses (no stage transition is
possible until the review lands, so the no-advance strike budget climbs by design).
Per the F4 rule + fresh mid_turn presence these must route to `stuck_turn` escalation
(owner question), NEVER a wedge; any WEDGE verdict on this row during the window is a
false-wedge candidate for the M2 hard gate and must be triaged against board_events +
the defers counters. This note is written BEFORE any of those events fire.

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
