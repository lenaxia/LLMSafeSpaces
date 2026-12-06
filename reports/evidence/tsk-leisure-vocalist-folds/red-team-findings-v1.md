# Red-team findings — lease ladder v3 (design 0073), report of record v1

## Reviewer attestation

Adversarial reviewer (red team), fresh context, separate session from the designer. Date: 2026-12-03.
Read, in full or in the load-bearing parts: `design/0073_2026-12-03_lease-ladder-v3.md`; `pkg/board/reconciler.go`
(rc1Reclaims, applyRenewTx, deliverLadderNudges/stampLadderNudgeTx, pendingCoupling, rc1PersonaClaims); `pkg/board/liveness.go`;
`api/internal/app/board_liveness.go`; `pkg/board/stage.go` ~700–979 (Heartbeat response/advisory arms, #2044 count-only);
`cmd/workspace-agentd/pi_state.go`; `cmd/workspace-agentd/pi_board_turnend.go`;
`reports/evidence/tsk-spherical-factory-generates/post-deploy-ladder-probes-v0.44.20.md` (probes A/B, residuals R1/R2/R3);
`gh issue view` #1847, #1906, #2043, #2044, #2100, #2124, #2127, #2128, #2129, #2130, #2131, #2132, #2133. Branch
`design/lease-ladder-v3-sensor-consolidation` @ `0b17b65da` (claimed anchors `eb784d6f1`). `design/0074` (the shipped
red-team companion) was deliberately NOT consulted — these findings are my own independent attacks. Attacks the design
already answers (anchor-before-delivery gap §3.4; #2129 stamp-first §6 row 6; multi-replica ordinals §6 row 7; publisher
scale vs the ~2s sweep budget — the presence consult is one batched read, publisher upserts are agentd-side O(active
sessions)/60s) were dropped, not filed.

---

## Findings

### F1 — The stale-mid_turn freeze's "bounded escalation" is defined nowhere: an infinite hold is permitted

**ATTACK:** A live agentd whose fold stops updating one session (§8.4's own stale-publisher scenario, the #2132 recreation)
leaves that session's `session_presence` row with `state='mid_turn'` past the ~5m freshness bound. Per §3.3 the row decays
to *unknown* and "unknown-with-last-state-mid_turn never wedges either: It freezes the row (renew-in-place, loud alert,
bounded escalation — §8)". §8.4 says "Stale-mid_turn → freeze + alert + bounded escalation (never wedge — §3.3)". The two
pointers are circular: no knob, no default, no escalation target, no auto-escalation verb is named anywhere in 0073. The
only bound that exists is `ChannelDownEscalation` (§8.1, 2h) — defined for *channel-down*, a different freeze class.
An implementer who ships freeze + alert and escalates never (operator sees the alert) satisfies the design text exactly.
**CLASS:** (b) false-alive. **SEVERITY: BLOCKER** — the design as written permits a possibly-dead claim's lease to be
renewed in place forever; this is precisely the #2132 silent-hold class the design exists to kill.
**THE FIX:** In §3.3 (and mirrored in §4's freeze rows and §7's loop), name the knob and the verb:
`MidTurnStaleEscalation` (default, e.g., 2h, aligned with `ChannelDownEscalation`), escalation target
`pending_input` origin `stale_presence` (owner question, same shape as `stuck_turn`), plus a born-red pin
(freeze → escalation within the bound).

### F2 — The ask chain re-arms leases outside G1's "exactly four, and nothing else", and repeated asks orbit with no counter

**ATTACK:** §3.3 wires the ask lifecycle through the existing `pendingCoupling` seam: `suspended_ask` publishes → the row
is staged `pending_input` origin=worker; the 10m deny bound frees the turn; when the ask resolves, `pendingCoupling`'s
resume write re-arms the lease in place (`reconciler.go:1414-1419`: `lease_expires_at=now()+LeaseDuration`, token kept).
That resume write is a lease movement owned by NONE of R1–R4 — contradicting §1's "lease_expires_at moves … by exactly
four authority classes, and nothing else" (as does the kept suspension freeze at `reconciler.go:453`/§4, the new
channel/stale freezes in §7, the nudge stamp's measure-window extension, and drift re-entry mints — all retained by the
composed design). The concrete failure rides the unspecified class: a worker (or a harness whose tooling asks permission
on every command — the #2127 shape was a REAL permission ask) can cycle ask → pending_input staged (the row leaves the
victims scan: `WHERE … NOT t.pending_input`, reconciler.go:396) → 10m deny → turn proceeds → ask resolves → resume
re-arms +45m → ask again. Within one turn the 4h ceiling bounds it; across turns (`turn_seq` increments, no per-epoch ask
ledger, no failure_count touch) the loop is unbounded: the ladder never even nudges the row, because flagged rows are
never victims. §6 row 8's bound ("an ask can cost at most deny-bound + one ladder cycle") is per-ask; nothing bounds
repeated asks. §5's suspended_ask row claims "board-side ceiling escalates" but §7's composed loop has no such arm —
only "suspended_ask & fresh → defer".
**CLASS:** (c) livelock + (b) false-alive. **SEVERITY: BLOCKER** — the design as written permits an unbounded claim hold
with zero progress, and its central G1 sentence is falsified by its own composition.
**THE FIX:** Two amendments: (1) rewrite §1's authority claim as two tiers — the four worker-evidence renewal classes,
plus an explicitly enumerated *system-lifecycle* class (suspension/channel/stale freezes, nudge stamps, pendingCoupling
resume re-arms, drift re-entry mints), each audited and bounded; (2) add an ask budget in §3.3: N ask-resolution cycles
per claim epoch (say 3, mirroring #2044) → the coupling escalates origin `ask_loop` to the owner instead of re-arming;
pin the multi-turn cycle born-red.

### F3 — The pi harness falsifies §3.4/§6-row-11's "anchored on the DURABLE harness event log": no durable tool-event log, no TOOL-part class, no state re-derivation, two writer processes

**ATTACK:** §3.4 claims `reaction_seq` is "anchored on the DURABLE harness event log — restart-stable, not a process
counter", and §6 row 11 claims "agentd's fold re-derives `reaction_seq`/`turn_seq` from the DURABLE harness event table
at boot". For pi pods none of this exists: the pi fold (`cmd/workspace-agentd/pi_state.go`) is an in-memory
`piStateAggregator`; its event vocabulary is `agent_start`/`agent_end`/`agent_settled`/`message_end`/
`session_info_changed` — there is **no TOOL-part event class to count**; the only durable artifact is the turn-end
journal (`pi_board_turnend.go`), which records turn *ends* only (and compacts, resetting its epoch basis, lines 56-63).
Worse for false-dead: after any `supervise-pi` restart the cells are fresh (`GenerationStart` resets busy, pi_state.go:345-354;
the journal has no `agent_start` records to re-derive from), so a worker 20 minutes into a long tool call is published
`state='idle'` — R4 absent, §3.5's due-mark leg fires, the nudge's measure window expires unanswered (the worker is
mid-tool, cannot heartbeat), and §7's WEDGE arm ("presence idle/unknown, channel healthy") lands on a live worker — the
2026-10-29 false-dead, on every pi-pod restart. And the single-writer premise ("agentd is the ONLY writer class", §3.2)
elides pi's two-process topology (sidecar serves MCP/spawns; supervise-pi folds) — the exact split whose file-bridge was
EROFS-dead in #2100; 0073 never says which process publishes or how the split is bridged.
**CLASS:** (a) false-dead + (f) spec-scope. **SEVERITY: MAJOR** — the anchoring and restart-stability claims are false
for half the harness fleet as written; the fix is scoped and nameable.
**THE FIX:** Amend §3.4/§6-row-11/§11-lane-1: either (a) scope v3's R3/R4 to opencode harnesses and pin pi pods to the
heartbeat floor explicitly (presence rows for pi sessions marked `unknown`-class, never authority), or (b) design the pi
lane's durable event journal (tool-part records + turn starts, dual-RW location per #2100-A) and name the publishing
process per topology. Add the post-restart false-idle pin either way.

### F4 — The #2043 re-key + R3 suppression lets the wedge verdict land on a live worker answering with tools

**ATTACK:** §4 re-keys #2043 to the platform-owned advance clock (`last_advance_at`, written only by R2 board writes) and
re-scopes it to suppress the reaction rung; §7's loop then reads "reaction suppressed when advance-lapsed" followed by
"sentinel live, no answer on either channel, presence idle/unknown, channel healthy → WEDGE". A heads-down implementer
doing 90+ minutes of legitimate non-board work (file edits, builds, tests — normal between charter milestones) is
mid_turn and R4-protected *while its turn runs*, but the sweep samples every 30s: the first lease-due that lands in an
idle gap between turns, with a live sentinel whose only answers were TOOL calls (reaction_seq > anchor, suppressed
because the advance clock is lapse-stale), files as "no answer on either channel" → WEDGE on a live, working worker. The
same worker is also never told it must heartbeat beyond the nudge prose; if it does heartbeat, #2044 caps it at 3
motionless cycles (~40m) and wedges it anyway — with no `board_record_progress`-class escape (see F7). Today's engine has
the same sharp edge (the lapse arm zeroes `EventsAfterNudge`/`Busy`, reconciler.go:592-601), but v3 claims the false-dead
constraint is answered (§1) and §5's reaction row claims the false-low direction merely "falls to the heartbeat floor" —
neither addresses a wedge verdict *fired on discounted genuine activity*.
**CLASS:** (a) false-dead. **SEVERITY: MAJOR** — a missing rule: the design never states what the wedge predicate owes a
row whose suppressed evidence was real tool activity.
**THE FIX:** Amend §7: the WEDGE arm requires the absence of TOOL-class answers too — a sentinel answered by tool calls
(even advance-lapsed) must route to the ceiling/escalation path (origin `stuck_turn`), never the wedge verdict; or
re-scope #2043's suppression to message-class evidence only (tools are activity; the #2130 ruling already makes reaction
tool-class). Pin: a tool-answering, non-board-writing worker past 90m escalates, never wedges.

### F5 — §3.3's 60s re-publish of every non-idle row contradicts §8.4's stale-session-row scenario: freshness does not bound a hung fold re-publishing a dead worker's mid_turn

**ATTACK:** §3.3: "a re-publish of every non-idle row every ~60s (the freshness proof)" — the re-publish writes the row,
so `published_at` (the freshness input, §3.2) refreshes. §8.4 then posits the #2132 recreation: "a live agentd whose fold
stopped updating one session's row: … the session row goes stale." Both cannot hold: a fold whose per-session frame
processing is stuck but whose loop runs re-publishes the frozen `mid_turn` cell every 60s with a FRESH `published_at`, so
the row never decays to unknown and R4 defers it sweep after sweep. The §5 table's claimed bound for this direction
("freshness ≤ ~5m decay") is wrong for exactly this row; the real bounds are the forced-settle on frame-silence (whose
default value is never named — "the existing synthesized-settle machinery (#1722)" is a reference, not a bound) and the 4h
ceiling. A dead worker (opencode died mid-turn, fold cell frozen mid_turn) can therefore hold its claim for up to 4h
before `stuck_turn` escalation — a false-alive hold ~5.3 lease windows long, against a budget of ≤2 except
publisher-down.
**CLASS:** (b) false-alive. **SEVERITY: MAJOR** — the spec's two sections give implementers contradictory instructions
for the same failure, and the load-bearing bound (frame-silence) is unnamed.
**THE FIX:** Pin §3.3/§3.2: `published_at` advances only when the underlying state cell changes or the fold observes
activity — the 60s re-publish writes a separate liveness column (or freshness reads `greatest(state_since,
last_frame_at)`-shaped facts, never write time). Name `FrameSilenceBound`'s default (e.g. 2× re-publish period), and
re-state §5's mid_turn stuck-true bound as forced-settle + ceiling, not freshness.

### F6 — The publisher-down escalation bound contradicts itself: "2× freshness + operator slack" vs "default 2h"

**ATTACK:** §6 row 16's budget line for publisher-down says "escalation at the channel bound (default 2× freshness +
operator slack)" — 2×~5m plus slack reads as ~15–30m. §8.1 says `ChannelDownEscalation` "(default 2h …)". These are
different numbers for the same knob in the same document; whichever an implementer picks, the other half of the doc is
violated, and the budget table's argued exception loses its meaning (at 2h, a dead claim under a dead agentd holds its
lease 2h+ with no nudge — 2.7 lease windows; at ~30m, the operator alert burden the 2h default was chosen to avoid).
**CLASS:** (d) unbounded latency. **SEVERITY: MAJOR** — one knob, two values; the budget's own carve-out needs its
number fixed to be checkable.
**THE FIX:** Pick one value in both places (§8.1 is the likelier intent), state the arithmetic against the budget's
"≤2 lease windows except publisher-down" line, and pin `ChannelDownEscalation` born-red in §11 lane 1.

### F7 — R2 is unbounded and the advance clock is gameable by cheap worker board writes (and its enumeration names a tool that is not in the shipped surface)

**ATTACK:** §1's R2 row: "Bound: none needed — a real write is the strongest evidence there is", and §5's row 2 claims
stuck-true is "n/a (bounded by what the worker actually does)". That is false in the worker-controlled direction: the
board-advance tool set includes worker-cheap writes — `board_update_story`'s `setCriteriaMet` on the worker's OWN claimed
row is #1946-legal, and a worker toggling one criterion bit every 40m keeps `last_advance_at` fresh forever, which
suppresses #2043 (R3 stays armed), resets #2044's motion detector (`last_advance_at > stage_entered_at`), and holds the
claim indefinitely with zero work — the exact orbit the #2044 budget exists to bound, escaping it through a class the
design declared bound-free. Separately, the R2 enumeration names `board_record_progress`, which does not appear in the
shipped board tool surface (move_stage, verdicts, update_story, read, heartbeat, wait, throttle, depose…); if it does not
exist, the only genuine advance resets are stage transitions and verdicts — making F4's sharp edge even sharper (no
cheap progress write exists for a mid-story implementer), and if it is planned, it is the cheapest gaming primitive of
all (a no-op progress call every 40m).
**CLASS:** (e) single-sensor corruption (the advance clock) + (b) false-alive. **SEVERITY: MAJOR** — a deliberate rule
gap ("none needed") that a charter-technically-compliant worker defeats.
**THE FIX:** Amend §1's R2 bound: the advance clock keys on *state-transitions and verdicts* (criteria toggles and
same-stage idempotent writes do not advance it; a `board_record_progress` tool, if added, must be content-bearing), or
add an epoch-level cap on R2 renewals without stage motion (the #2044 shape generalized). Verify/correct the
`board_record_progress` enumeration against the actual tool set.

### F8 — The mixed rollout seam re-creates the 2026-10-29 false-dead: engine v3 on with the publisher off degrades worse than "exactly as today"

**ATTACK:** §3.6: rows absent (flag-off, unrolled pod) "degrade to the no-evidence rung — the heartbeat floor — exactly
as `NilLiveness` does today." That equivalence is false once lane 3's demotions ship: *today* the no-evidence rung's
mid-tool worker is still protected by the busy-renew arm (`reconciler.go:648-667`, the 2026-10-29 live-fire's fix); v3
DELETES that arm (§4, "DELETE"). So in any window where `board.ladderV3` is on for a workspace whose agentd publisher is
off or unrolled (staggered rollout, pod skew, flag order unspecified in §11), a worker inside a long tool call has no
busy arm, no presence row (no R4), cannot heartbeat mid-tool, and §7's loop wedges it one measure window after the
nudge — three healthy workers killed mid-`sleep`-poll, the incident the design's own §1 cites as the false-dead
constraint. §11 sequences the lanes but never pins the two flags' relative order or a per-workspace coverage gate.
**CLASS:** (a) false-dead (migration seam). **SEVERITY: MAJOR** — the failure needs only a plausible flag-order/skew,
not a mis-implementation beyond it.
**THE FIX:** Pin §11: the engine consult flips on per-workspace only when that workspace's presence channel is observed
fresh (a coverage gauge feeding the flip gate), and the busy-map demotion (lane 3) is additionally conditioned on
presence soak — during the soak the busy arm stays as a belt under R4, contradicting §4's "DELETE" only temporarily and
loudly.

### F9 — The one-cheap-tool reaction orbit is bounded only by the 90m lapse arm; row 2's budget line overstates it

**ATTACK:** A worker answering each nudge with exactly one trivial tool call (`bash true`) moves `reaction_seq` past the
anchor, so R3 renews (+45m per cycle, per §1's renewal semantics) — and R3 renewals carry no counter: the #2044 budget
counts only R1 heartbeat responses (§4: "unchanged on the response channel"), and R3 renewals do not touch the advance
clock, so the #2043 arm is the sole bound. The orbit runs nudge → tool → renew for the full
`HeartbeatLapseThreshold` (90m) before suppression, then one more window to the wedge — ~100m total, i.e. 2 lease
windows + 1 measure window, at or past the row-16 budget's "≤2 lease windows" line, while §6 row 2 claims "Park→wedge
≤ 1 measure window + 1 sweep" (true only for the zero-tool silent worker).
**CLASS:** (c) livelock / (d) latency. **SEVERITY: MINOR** — bounded, but the budget line as written is wrong for the
cheapest gaming shape.
**THE FIX:** Either count no-advance R3 renewals against the #2044 budget (a strike is a strike, whatever channel
answered), or re-state row 2's bound honestly (≤ lapse-threshold + 1 window for the tool-answering shape) and pin the
`bash true` orbit cadence.

---

RED-TEAM VERDICT: FAIL
Two BLOCKERs stand: the stale-mid_turn freeze's "bounded escalation" is asserted twice and defined nowhere (F1 — an
infinite false-alive hold is permitted as written), and the ask chain both violates G1's "exactly four, and nothing
else" via the pendingCoupling resume re-arm and orbits repeated asks with no counter, no nudge, and no bound (F2) —
both are one-rule amendments, but they are load-bearing and must land in 0073 before approval.
