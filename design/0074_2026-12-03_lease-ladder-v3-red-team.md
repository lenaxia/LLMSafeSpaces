# Lease ladder v3 — red-team report (the adversarial pass of record)

**Status:** shipped with `design/0073_2026-12-03_lease-ladder-v3.md` (the design does not pass
without this report — the lane's binding process). Story `tsk-leisure-vocalist-folds`.

## 1. The engagement

- **Reviewer:** a separate, fresh-context adversarial session (not the designer, no shared
  context beyond the repo) — `velvet-brochure-mows`, chartered to construct the five attack
  classes (false-dead, false-alive, livelock, unbounded latency, single-sensor corruption)
  against the design and the code it amends.
- **Inputs read by the reviewer** (attested in
  `reports/evidence/tsk-leisure-vocalist-folds/red-team-findings-v1.md`): design 0073 (first
  draft), `pkg/board/reconciler.go`, `pkg/board/liveness.go`,
  `api/internal/app/board_liveness.go`, `pkg/board/stage.go` (the heartbeat handler),
  `cmd/workspace-agentd/pi_state.go` + `pi_board_turnend.go`, the v0.44.20 probe evidence, and
  issues #1847, #1906, #2043, #2044, #2100, #2124, #2127, #2128, #2129, #2130, #2131, #2132,
  #2133.
- **Findings of record:** the reviewer's file, verbatim, is §2 below (9 findings:
  2 BLOCKER, 6 MAJOR, 1 MINOR). First-draft verdict: **FAIL**.
- **Disposition:** every finding was accepted and closed as a one-rule amendment to 0073
  (§3 records the resolution mapping). No finding required a structural change — each closed
  with a named bound, a budget, or a named escalation target, which is itself evidence for the
  evolve ruling (0073 §10).
- **Confirmation pass:** §4.

## 2. Findings (verbatim, the reviewer's report of record)

> The verbatim findings live at
> `reports/evidence/tsk-leisure-vocalist-folds/red-team-findings-v1.md` (the reviewer authored
> that file directly — separate-context provenance). Summary index:
>
> - **F1 (BLOCKER, false-alive):** the stale-mid_turn freeze's "bounded escalation" was asserted
>   twice and defined nowhere — an infinite hold was permitted as written.
> - **F2 (BLOCKER, livelock + false-alive + spec hole):** the ask chain re-armed leases outside
>   G1's "exactly four, and nothing else" (the pendingCoupling resume write), and repeated asks
>   orbited with no counter, no nudge, and no bound.
> - **F3 (MAJOR, false-dead + scope):** the pi harness falsifies the "durable event log"
>   anchoring — no durable tool-event log, no TOOL-part class, two writer processes; post-restart
>   false-idle would wedge live mid-tool workers on every pi-pod restart.
> - **F4 (MAJOR, false-dead):** the #2043 re-key + R3 suppression let the WEDGE verdict land on a
>   live worker answering with tools — the design never stated what the wedge predicate owes a
>   row whose suppressed evidence was real tool activity.
> - **F5 (MAJOR, false-alive):** the 60s re-publish contradicted the stale-session-row scenario —
>   freshness as write-time could not bound a hung fold re-publishing a frozen cell; the
>   load-bearing forced-settle bound was unnamed.
> - **F6 (MAJOR, latency):** the publisher-down escalation bound had two different values in the
>   same document (2×freshness+slack vs 2h).
> - **F7 (MAJOR, single-sensor + false-alive):** R2 was declared bound-free and the advance clock
>   was gameable by cheap worker board writes (criteria toggles); the enumeration named
>   `board_record_progress`, which is not in the shipped tool surface.
> - **F8 (MAJOR, false-dead migration seam):** engine v3-on with the publisher off (flag
>   skew/staggered rollout) re-creates the 2026-10-29 mid-tool false-wedge — the busy arm was
>   deleted with no coverage gate.
> - **F9 (MINOR, livelock/latency):** the one-cheap-tool reaction orbit was bounded only by the
>   90m lapse arm; row 2's budget line overstated it.
>
> First-draft verdict line: **RED-TEAM VERDICT: FAIL** — F1 and F2 stand as BLOCKERs.

## 3. Dispositions (designer's resolution of each finding, folded into 0073)

| Finding | Severity | Resolution (0073 §) |
|---|---|---|
| F1 | BLOCKER | `MidTurnStaleEscalation` named: default 2h, freeze → `pending_input` origin `stale_presence`, born-red pin freeze→escalation-within-bound (§3.3, §8.4, §7) |
| F2 | BLOCKER | G1 restated as the **two-tier authority spec**: the four worker-evidence renewal classes + an enumerated, audited, bounded system-lifecycle tier (suspension/channel/stale freezes, nudge stamps, resume re-arms, drift re-entry mints); `AskEpisodeCap` (default 3) counts ask-resolution cycles per claim epoch → escalate origin `ask_loop`; multi-turn ask cycle pinned born-red (§1, §3.3, §7) |
| F3 | MAJOR | Harness scoping: R3/R4 authority is opencode-scoped; pi rows publish as diagnostic-class (never authority) until a durable pi journal lane lands (§11 lane 5); the publishing process is named per topology; **the boot rule** — post-restart sessions re-publish `unknown` until re-derivation, never a false idle/dead; post-restart false-idle pinned born-red (§3.4, §6 row 11, §8.3) |
| F4 | MAJOR | The wedge predicate requires zero post-anchor TOOL answers: a sentinel answered by tool calls (even advance-lapse-suppressed for renewal) routes to the `stuck_turn` escalation, never the wedge verdict; pin: a tool-answering non-board-writing worker past 90m escalates, never wedges (§7, §4 #2043 row) |
| F5 | MAJOR | Freshness re-specified: the re-publish IS the attestation (write-time refresh is correct); the frozen-but-attested cell is bounded by the OTHER two clocks — `FrameSilenceBound` (10m, frame-silence AND no-tool-in-flight AND a harness-authority cross-check; frame silence alone never settles) and the ceiling; §5's mid_turn bounds restated as the three-clock form (§3.3, §8.4, §8.5) |
| F6 | MAJOR | One value everywhere: `ChannelDownEscalation` default 2h, with the budget arithmetic stated (2h ≈ 2.7 lease windows — the argued exception's named cost) and the born-red pin in §11 lane 1 (§8.1, §6 row 16) |
| F7 | MAJOR | R2's advance clock keys on **stage transitions, verdict writes, and claim mints only** — criteria toggles (#1946 grants), reads, heartbeats, and same-stage idempotent writes do not advance it; `board_record_progress` removed from the enumeration (not in the shipped surface; if ever added it must be content-bearing) (§1 R2) |
| F8 | MAJOR | Rollout coverage gate: the ladderV3 flip is per-workspace conditioned on that workspace's presence channel being observed fresh (a coverage gauge feeds the flip gate); the busy-arm demotion is additionally conditioned on the presence soak — during soak the busy arm stays as a temporary, loudly-marked belt under R4; the flags' flip order is pinned: publisher first, engine consult second, demotions last (§4 busy row, §11 lane 3) |
| F9 | MINOR | The #2044 budget counts motionless cycles of EVERY presence-shaped renewal (R1 responses AND no-advance R3 renewals — a strike is a strike, whatever channel answered); row 2's bound restated for both shapes (zero-tool ≤ 1 window; tool-answering ≤ cap × window ≈ 40m); `bash true` orbit cadence pinned (§1 R3, §4 #2044 row, §6 row 2) |

## 4. Confirmation pass

The amended 0073 (all nine resolutions folded) was returned to the same adversarial reviewer
for a closure check: each BLOCKER/MAJOR verified as closed-or-adequately-scoped in the amended
text, and a fresh check that the amendments did not open a new attack surface. The reviewer's
confirmation verdict is recorded below.

### CONFIRMATION (velvet-brochure-mows, on the amended 0073)

Closure pass on the amended `design/0073_2026-12-03_lease-ladder-v3.md` @ `905a558bf` (§§1, 3.3–3.5, 4, 5, 6, 7, 8, 11 re-read against my attacks) and 0074 §3's disposition table, 2026-12-03. Each verdict checks the amended text against the ATTACK I constructed, not the label.

- **F1 — CLOSED.** `MidTurnStaleEscalation` is named with default (2h), escalation target (`pending_input` origin `stale_presence`), a place in §7's composed loop, the Tier B bound row, and the born-red freeze→escalation-within-bound pin (§3.3, §8.4) — the circular "bounded escalation" is gone; the infinite hold is not permitted.
- **F2 — CLOSED.** G1 is restated as the closed two-tier enumeration (the pendingCoupling resume is Tier B, bounded by `AskEpisodeCap`), and the repeated-ask orbit is counted per claim epoch with a named escalation (`ask_loop`) in §7's loop and a born-red multi-turn pin — the unbounded ask→stage→deny→resume hold terminates in 3 cycles. (The residual never-resolving-ask shape lands in the existing, now-visible owner-wait semantics — §12's declared boundary — not an unbounded ladder hold.)
- **F3 — CLOSED.** §3.4 scopes R3/R4 authority to opencode harnesses, demotes pi rows to a non-authority diagnostic class (`harness='pi'`), names the publishing process per topology, and adds the boot rule (unknown-until-re-derived, pinned) — the post-restart false-idle→false-wedge path and the false "durable event log" anchoring claim are both dead, with lane 5 holding the pi promotion path.
- **F4 — CLOSED.** §7's WEDGE arm now requires "no post-anchor TOOL answer", and the suppressed-reaction row routes a tool-answered sentinel to the `stuck_turn` escalation, never the wedge verdict (§1 R3, §4 #2043 row) — my heads-down implementer is escalated to an owner question, not killed.
- **F5 — CLOSED.** The amendment chose the stronger resolution: `published_at` write-time is kept AS the loop's attestation, and the frozen-but-attested cell is bounded by the other two named clocks — `FrameSilenceBound` (10m, with the harness-authority cross-check; frame silence alone never settles, protecting the 2026-10-29 silent build) and the 4h ceiling (§3.3, §8.4/§8.5) — both directions of the hung-fold attack are bounded.
- **F6 — CLOSED.** `ChannelDownEscalation` is 2h in §8.1, §6 row 16, and §1 Tier B, with the budget arithmetic stated (2h ≈ 2.7 lease windows — the argued exception's named cost); one value everywhere.
- **F7 — CLOSED.** The advance clock keys on stage transitions, verdict writes, and claim mints only; criteria toggles (#1946 grants), reads, heartbeats, and same-stage idempotent writes are excluded, and `board_record_progress` is removed from the enumeration — no cheap repeatable worker write can keep the clock fresh.
- **F8 — CLOSED.** §11 lane 3 pins the flip order (publisher → engine consult → demotions) and the per-workspace coverage gate, with the busy arm as a temporary, loudly-marked belt during soak — the v3-on/publisher-off skew cannot reach the 2026-10-29 mid-tool false-wedge.
- **F9 — CLOSED.** The #2044 strike budget counts motionless R3 renewals alongside R1 responses (§1 R3, §4, §7), and §6 row 2 restates both shapes' bounds — the `bash true` orbit trips the cap in 3, not 90m.

**New-attack notes (adversarial glance at the amendments; none blocking):**

1. **§6 row 2 vs the F4 rule — two terminals for one shape (text reconciliation needed before the pins are authored).** Row 2's amended tool-answering shape ends "then wedge", while the F4 rule (§7, §1 R3) forbids a wedge on any tool-answered sentinel — the two born-red pins as written are mutually exclusive. Both terminals are bounded and safe (a wedge clears the claim; `stuck_turn` asks the owner), so this is not a safety hole: restate row 2's tool-answering shape as terminating in the `stuck_turn` escalation, the governing principle.
2. **§3.5's due-mark leg lacks the harness-class filter.** §3.4 demotes pi rows to "diagnostics only", but §3.5's store-native due-mark predicate (`presence.state='idle' …`) carries no class qualifier — a plausible implementation makes diagnostic rows load-bearing in the false-dead direction (a fresh, possibly-wrong pi idle row truncating a live lease), contradicting the scoping. One-line pin: the §3.4 class filter applies to every presence consult, the due-mark leg included.
3. **The F4 rule softens the orbit terminal.** A one-tool-call-per-episode worker now ends at a claim-preserving owner question rather than a claim-clearing wedge (pending_input rows keep tokens and leave the victims scan). Consistent with the design's own activity-without-progress ruling, and the strike budget still terminates the orbit in ~40m — but the `stuck_turn`/`ask_loop` escalation backlog must surface in `board_health`'s `pending_input_by_origin` (the #2124 lesson: escalations must not be silent); worth a lane-2 pin.
4. **R2 narrowing + strike widening parks healthy deep work in owner questions.** A genuine implementer in a long no-stage-transition stretch (non-board tools, many short turns) accumulates motionless R3 strikes at each caught-idle nudge and escalates within ~40–90m with its claim held. That is the designed presence-without-progress posture (advance-or-declare), not a safety failure — the lane-4 soak should watch the `stuck_turn` escalation rate as a false-positive metric.

CONFIRMATION VERDICT: PASS — all findings closed, no new blockers

## 5. What the red team proved about the design

1. The five charter attack classes were each constructible against the first draft — the
   charter's "the red-team report ships with the design or the design does not pass" clause
   earned its keep: two of the nine findings (F1, F2) were load-bearing spec holes, not tone.
2. Every finding closed as a named bound, budget, or escalation — none required changing the
   decision graph's shape. This is the evolve-vs-rebuild ruling's strongest single data point
   (0073 §10): the consolidated graph is reachable by demotion plus bounded rules.
3. The sensor failure-mode table's core claim survived adversarial review in its amended form:
   no single sensor's corruption flips safety — the kill-power sensor (stale mid_turn) is
   forbidden from wedging by rule, and the worker-controlled classes (R1/R2) are writes the
   worker must actually perform, with their orbits budgeted (#2044, `AskEpisodeCap`, the
   transitions-only advance clock).
