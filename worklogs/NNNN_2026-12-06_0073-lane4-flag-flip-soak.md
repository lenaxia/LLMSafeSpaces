# 0073 lane 4 — the flag flip + staged soak (§11, operator-facing)

**Story:** tsk-pristine-mosaic-puzzles (epic "Board reliability round 3 — lease ladder v3
implementation"). **Design:** `design/0073_2026-12-03_lease-ladder-v3.md` §11 lane 4 —
"Flag flip + soak: default-on behind staged rollout with the counter/board_health review
(the #2100 pattern: `due_marks_total{trigger=event/presence}` share, zero false-wedge
escalations), plus the false-positive metric the confirmation pass named (note 4): the
`stuck_turn` escalation rate during soak". The lane ends with the v1 emission machinery
retirement decision behind its owner gate.

**Stacking:** on `feat/0073-lane3-demotions-cleanup` (PR #2181) — the flip order is pinned
"publisher first, engine consult second, demotions last", so the demotions' code sits
beneath this change in the stack and merges before it. Evidence lives in
`reports/evidence/tsk-pristine-mosaic-puzzles/`.

## The flip (the code change)

Two defaults, both kill-switchable:

1. **`LLMSAFESPACES_BOARD_PRESENCE_PUBLISHER` (agentd) defaults ON.**
   `boardPresencePublisherEnabled`'s seed flips false→true — the exact
   `boardTransportV2Enabled` discipline (resolved once per process; the env stays the
   rollback lever restoring the dark pre-0073 posture after a restart). No pod-spec
   injection was ever needed: the #2100 precedent (presenceV2's agentd half) is
   default-on-in-code with the env as the kill-switch only. The default-on construction
   keeps the honest degradation: `newBoardPresenceSinkForAuthority` without automation
   deps builds NO sink (the loud-once unwired boot rule) — the flip must never fabricate
   a publication capability the environment cannot back. Pinned:
   `TestPin_0073_FlagDefaultOn_UnwiredWithoutDeps` (replaces the default-OFF pin; the
   fold-level FlagOff pin in sessionstate constructs the nil sink directly and stands
   verbatim — the kill-switch's effect at the fold level is unchanged behavior).

2. **`board.ladderV3` (API engine consult) defaults ON.** Three surfaces flip together:
   viper (`v.SetDefault("board.ladderV3", true)`), helm `values.yaml` (`board.ladderV3:
   true`), and the api-deployment template's dig default. `LLMSAFESPACES_BOARD_LADDERV3
   =false` (env) / `board.ladderV3: false` (values) is the kill-switch restoring the v2
   graph verbatim. Pinned: `TestConfig_Board_LadderV3_DefaultOnAndKillSwitch` (config
   load, both directions) + `TestBoardKillSwitch_LadderV3DefaultOnAndKillSwitch` (chart
   render: default "true", explicit false renders "false" — dig honors it, the
   `board.enabled` false-honoring class).

No behavior change rides the flip beyond the flags' own resolution: every v3 arm is
unchanged code (lanes 2/3, PRs #2158/#2181), and the v2 graph is unchanged code. This is
deliberately the smallest diff that can carry the design's §11 lane-4 posture.

## Why one release carrying both defaults is the STAGED rollout (not a violation of the
pinned order)

The pinned order — publisher first, engine consult second, demotions last — held in the
LANDINGS (PR #2146 → PR #2158 → PR #2181, stacked). For the runtime activation, the
per-workspace coverage gate (red-team F8, lane 3) is what stages the rollout:

- agentd delivery applies on pod refresh (`OnRefresh` policy) — a running pod keeps its
  old agentd (publisher dark) until the workspace's natural refresh; each workspace
  flips in its own order.
- A workspace without a channel row (old agentd, or env=false) is the FEATURE-OFF shape:
  the engine's `ladderV3Active` consult answers false and its rows take the v2 graph
  verbatim. The default-on `ladderV3` flag is inert there.
- Only when the new agentd starts publishing (channel fresh) does the consult engage for
  that workspace — publisher first, engine consult second, per workspace, by
  construction. A channel row that goes stale later routes its victims to the
  channel-down FREEZE (lane 3's re-route) — never a nudge it cannot deliver, never a
  wedge on a worker it cannot observe.
- Demotions last: the busy arm stays the loudly-marked R4 busy_belt through the soak
  (lane 3's temporary exception, `source=busy_belt` audited); its removal is the
  post-soak owner review, never silent.

So the 2026-10-29 mid-tool false-wedge class cannot be re-created by this flip: v3 never
engages on an unmeasured workspace, and the belt + the F4 rule hold the mid-tool
protection during the soak.

## The soak contract (the #2100 pattern — what the release cycle must show)

Baseline captured pre-flip (`reports/evidence/tsk-pristine-mosaic-puzzles/pre-flip-baseline.md`):
v0.44.25, both flags dark (v0.44.25 predates the LADDERV3 chart wiring; publisher env
absent), `due_marks` event=11 / sweep_lapse=52 / presence=0 (event+presence share ≈
17.5%), wedges=2 (v2-era), no v3 counters, `board_health.event_channel` never-folded.

With the flip deployed, one release cycle of counters/board_health is reviewed against
the design's three metrics:

1. **`board_due_marks_total{trigger=~"event|presence"}` share ≥ 90%** — the two fast
   paths (ABI turn-end + the §3.5 presence scan) must own ladder entries; the sweep's
   `sweep_lapse` backstop is the ≤10% residue.
2. **Zero false-wedge escalations — the hard gate.** The soak must show zero wedges on
   rows whose presence was fresh/mid_turn (the #2132 class), zero mid-tool kills, and
   every escalation landing as an owner question (audit row + `board_health
   .pending_input_by_origin` + `board_ladder_v3_escalations_total{origin}` — never
   silent). Wedges on genuinely-dead rows are the counter's honest true-positive class;
   each soak-window wedge is triaged against the audit trail in the review.
3. **The `stuck_turn` escalation rate** (the confirmation pass's note 4, red-team 0074):
   genuine deep work — long no-stage-transition stretches answering sentinels with tool
   activity — lands in owner questions rather than wedges BY DESIGN (the F4 rule);
   `board_ladder_v3_escalations_total{origin="stuck_turn"}` over the window is the
   honest false-positive meter for whether the advance-clock keying (R2) and the #2044
   strike budget are tuned right. Recorded as a rate with the window's claim-count
   denominator, with the honest assessment attached.

Then the v1 emission machinery retirement decision — the owner gate. The v1 surface
(the file-artifact emission machinery: `.opencode-board-workers`/`-advances`/
`-turnends` registry tails, the v1 emission path behind `LLMSAFESPACES_BOARD_PRESENCEV2`)
stays untouched by this flip; its deletion is a separate decision recorded go/no-go by
the owner against the soak evidence BEFORE any machinery is deleted.

## Verification on this tree

- `go build ./...` — clean.
- `go test ./pkg/board/ -count=1` — 399 pass (hermetic; the PG integration pins run in
  CI's secrets lane, as for lanes 2/3).
- `go test ./cmd/workspace-agentd/ -run "TestPin_0073|TestPresence|Publisher" -count=1`
  and `./cmd/workspace-agentd/sessionstate/` — green.
- `go test ./api/internal/config/ -run TestConfig_Board -count=1` — green (both
  directions).
- `go test ./api/internal/app/ -run "TestPin_2100|TestPin_0073|TestPin_2118|TestPin_2130"
  -count=1` — green.
- helm chart tests with helm v3.16.4 on PATH: `go test ./helm/ -count=1` — all green
  (41s), including the new LadderV3 render pin.
- `TestSupervisePiSubprocess_GracefulShutdown` fails on the CLEAN base (lane-3 tip,
  stash-verified) — pre-existing, environment-dependent, unrelated to this diff (same
  class as PR #2181's CI "Origin plugin freeze pin" timeout flake).

## Post-merge sequence (the operator legs this lane owns)

1. Merge order: #2181 (demotions) then this PR (the flip) — the stack already encodes it.
2. Release cut (v0.44.26+) — the flip rides the train; the agentd binary re-pins with it.
3. Ops-repo bump (the GitRepository tag + the four image tags, one PR) — the staged
   rollout begins per-workspace as pods refresh.
4. One release cycle of counters/board_health — the three-metric review recorded in the
   evidence dir; zero false-wedge escalations is the hard gate.
5. The v1 retirement decision — owner go/no-go recorded before any v1 deletion.

## Review round r1 — the coverage gate's never-published hole (merge-gating, CLOSED)

The AI review (formal CHANGES_REQUESTED at head `165140bb`) found the one real defect
this flip could expose: `ladderV3Active` returned `!ch.Stale` — and `ChannelState` answers
a MISSING channel row `Stale=false` ("absent is not down") — so a never-published
workspace (the old-agentd / kill-switched shape during the staged rollout) resolved the
F8 coverage gate **v3-ACTIVE**. The function's own doc, the PR body, the config/values/
template comments, and this worklog all claimed the opposite ("both answer false"). The
bug is lane-2 code, inert on main while the flag defaulted off; the default flip makes it
load-bearing — old-agentd workspaces would have taken the v3 graph (the R1 quantum
compression at minimum) instead of the v2 graph.

**The fix** (`pkg/board/ladder_v3.go`): the row-existence guard — `ch.LastBeatAt.IsZero()
→ false`. The missing row is the feature-off shape; the gate keys on the row's own
existence, never on a staleness derivation a missing row cannot carry. The other
`ChannelState` consumers were verified correct for the missing-row shape before fixing
(`stalePresenceChannels` and the lane-3 channel-down freeze key on `Stale=true` — a
missing row never reaches them; `board_health`'s never_published line reports the
feature-off shape honestly).

**Born-red verification** (local PG: zonky PG16 on :5433, api/migrations chain applied
via golang-migrate, TEST_DATABASE_URL; the prior workers' /tmp/opencode/pg setup
rediscovered and rebuilt fresh):

- `TestPin_V3_CoverageGate_NeverPublishedRowTakesTheV2Graph` — the new pin: a
  never-published workspace (claim, NO seedPresence, NO channel row) + flag on → the
  no-evidence floor arms the sentinel, and the heartbeat response renews for the FULL
  LEASE (the v2 quantum); the ramp leg then seeds the first publication and proves the
  response takes the v3 window (the per-workspace staging is the publisher's own doing).
- RED on the pre-fix tree (guard temporarily removed): the first leg failed with
  `"197.065683ms" is not greater than "1s"` — the quantum compressed exactly as the
  review predicted. GREEN with the guard.
- No regression: the FULL pkg/board integration suite (90s, every PG-harness pin) and
  the app-side board integration pins (`TestPin_2100|2118|2130|0073`) all green on the
  fixed tree.

**Event-delivery outage note (#1844)**: GitHub dropped the PR's pull_request events this
round (zero check-runs on the pushed heads; the run-watchdog posted the delivery-fault
comments). Recovery used the documented levers: workflow_dispatch on ci.yml + pr-review.yml
(the #1844 dispatch recovery — it re-dispatched CI automatically) and the `/review`
comment for the formal review round. The review round itself landed the verdict above.


## The merge under main + review round r2 — the instrument's counter-reset semantics (CLOSED)

Main moved under the branch (the pi authority mount #2184 + the model/status seam landings):
merged origin/main as 6e50eb3c7 — CHANGELOG both-entries-keep (lane 4 + lane 3 above main's
pi-track rows, the 0ab3eddf3 order); the three auto-merged Go seams (app.go, agentd main.go,
sessionstate_wiring.go) audited semantically — the publisher+engine co-activation and the pi
authority mount both survive, the agentd init order unchanged (reseed → watchdog → publisher),
the [Am. 2a] interrupter re-point stays first and unconditional, the stale-channel arm still
routes to the watchdog FREEZE. Full battery re-verified on the merged tree (fmt/build/vet,
helm chart, flag pins, pkg/board integration suite on a rebuilt local PG harness, the app
board pins, the coverage-gate pins, the TestPi* wiring pins, sessionstate).

The r2 review (on the merge head) returned CHANGES_REQUESTED with two findings, both in the
soak-review instrument — none in the flag wiring:

1. **Counter-reset handling (the real one)**: `review()` did naive fleet-total delta
   subtraction. Prometheus counters reset to zero on every api pod restart, and the flip
   release itself restarts both pods between the pre-flip baseline and the window start —
   day-one soak numbers would render silently corrupted (negative deltas, garbage M1/M2/M3)
   with no signal: exactly the evidence the v1-retirement owner gate would read as real.
   Fix: per-pod per-metric monotonicity in `deltas()` — every decrease is a process restart:
   the pod's delta is CLAMPED at the post-reset value (the floor of the true increase; the
   pre-restart segment is unrecoverable) and reported LOUD per pod+metric
   (`!! counter reset detected for pod <ip>: <metric> <pre> -> <post>`); vanished/new pods
   (an api rollout re-creates replicas — the day-one shape) are the same class, counted from
   post-start values, loudly; when resets touch the wedge-class counters (`board_ladder_
   wedges_total`, `board_ladder_v3_wedges_total`, `board_ladder_v3_escalations_total`) the M2
   line carries the hard-gate caveat — a zero wedge delta over a reset window is
   undercount-prone, never a clean verdict. The general reset block ends with the operational
   guidance: re-snapshot (baseline) AFTER pod restarts for clean full-window numbers.
2. **M3's denominator (docs-truth, advisory)**: the header + soak-plan.md promised the
   claim-activity denominator while the code computed stuck/nudges and recorded no claim
   count. Fix: M3 now names its nudge denominator (the escalations-per-nudge rate) AND
   prints the window's claim activity as context — `board_turn_advances_total` (the
   board-advancing turn-ends, the claim-activity proxy) with its own per-advance rate;
   soak-plan.md's metric-3 wording aligned (nudge denominator primary, claim count as
   context) and its counter-reset discipline note added.

**Pins** (`scripts/soak_review_script_test.go` — executing the REAL script over fixture
snapshots planted in a scratch tree): the clean-monotonic parity leg (no loud lines, the
plain arithmetic byte-identical), the per-pod-decrease leg (the finding's exact shape: 10
resets named, the clamped fleet deltas pinned exactly — `98/104 = 94.2%`, never the naive
`-52/-56` garbage; the M2 caveat fires), and the rollout-replacement leg (day one: 2
vanished + 2 new pods, post-start-value arithmetic, the caveat). Born-red verified by
swap: leg 2 FAILS on the pre-fix script restored from HEAD (missing every `!!` line and
every clamped string) and passes on the fixed tree. Smoke check: the fixed review over the
REAL recorded snapshots (baseline → premerge-check2) renders the pre-flip-baseline.md
numbers unchanged (event +4, sweep +7, 36.4%, 6 nudges, 1 renewal) plus the new
claim-activity context line — behavior parity on real data.

The repo lints no scripts (no shellcheck gate in Makefile/workflows) — the pins are the
gate. `make fmt-check`, `go vet ./scripts/` clean; the scripts suite green.
