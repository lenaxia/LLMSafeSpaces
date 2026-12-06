# 0073 lane 3 — sensor demotions + cleanup: advisory-only busy/movement/index, hub cursor deletion, coverage-gated flip order

**Story:** tsk-distant-balcony-tints (epic "Board reliability round 3 — lease ladder v3
implementation"). **Design:** `design/0073_2026-12-03_lease-ladder-v3.md` §§2, 4, 11 lane 3,
amended by the #2151 design review's accepted amendments 1, 2, 11 (the issue's binding
comment). Stacked on lane 1 (PR #2146, the presence store + publisher) and lane 2 (PR #2158,
the engine consult behind `board.ladderV3`, default OFF).

## Scope ruling (the lane boundary)

Lane 3 is the DEMOTION + CLEANUP half: the busy map, movement frames, and
`session_index.message_count` deltas become advisory-only (badge + the #2047 QuietFor clock +
diagnostics, plus the §2/§8.4 `presence_inconsistent` triangulation alert); the liveness hub's
process-local cursors, nudge send-marks, first-observation baselines, and the #2100-B
rebaseline machinery are DELETED (absolute presence replaces deltas); the applyRenewTx
fresh-due-mark guard stays as the belt (§4's demote-to-belt row); board_health gains the
presence-channel age line (§3.2, the #2100 lesson applied to the new evidence channel). The
soak (lane 4) and the pi journal (lane 5, declined for now) are not this lane.

## What was built

**The busy BELT (§4 busy row + the F8 rollout note, amendments 2/11).** The busy arm demoted
from the silent `busy_gate` renewal to the R4-shaped BELT: a freeze-class deferral
(`source=busy_belt`, `RenewSourceBusyBelt`) — renew-in-place, the nudge slot SURVIVES (a
queued sentinel is answerable at the turn boundary through the response arm), one
`defer` audit row per cycle, and `busy_renews` still climbs to the `boardBusyRenewCap=3`
bound (the deferral write counts it in-statement, the old renewal write's CASE discipline).
Two consult sites: the v2 belt reads the observation's `Busy` (the lives seam — v2 victims
are still observed); the v3 belt consults the ADVISORY busy map through the
`AssigneeBusySource` BADGE seam (`busyBeltSaysBusy`) so lane 2's row-3 pin stands verbatim
(the v3 consult never asks the three-exhaust-legs composition). The demotion's COVERAGE GATE:
an authority-class presence row publishing idle or dead VETOES the belt
(`busyBeltRowVeto`) — the published truth is the busy fact (matrix row 3, #2132). Absent
rows, non-authority (pi) rows, and mid_turn/unknown rows keep the belt — amendment 11's
posture: pi rows can never carry R4, so the belt is their 2026-10-29 protection until a
durable pi journal lands. TEMPORARY by design: this is the soak posture; the post-soak owner
review (lane 4) removes the belt and the busy map goes badge+#2047-only.

**The v2 silence verdict, re-keyed (§3.4/§4).** The in-process ordinal marks are deleted, so
`decideVictimV2`'s old split — `!NudgeMarkKnown` re-nudge (the R3 re-nudge loop, §4's DELETE
row) vs the `EventsAfterNudge` measured wedge — dies with them: the v2 silence verdict is
the HEARTBEAT FLOOR (item 6: deliver-a-message + call-a-tool; the nudge contract's first
move is board_heartbeat), the same shape the no-evidence rung always took. The
movement/reaction seam ARMS stay (the interface contract — fake sources still answer them,
pinned by the surviving fake-source suite); the PRODUCTION source answers neither.

**The hub deletions (§2's demotion table, the charter's deletion list).** From
`api/internal/app/board_liveness.go`: the `cursors` map + `boardLiveCursor` + the
first-observation baseline block (the #2100-R2 machinery); the `nudges` map +
`boardNudgeMark` + `markNudge` + `nudgeMarkTTL` (the in-process ordinal answer);
`Rebaseline` (the #2100-B masking fix — there is no baseline to re-base); the reaction-class
stamp index (`framesTool`) and the opaque-class index (`framesOpaque`) — both had the delta
comparisons as their only readers; the global frame `counter`. The due-mark consumer's hub
coupling died with it (`newBoardTurnEndConsumer` lost the hub param; a landed due-mark has
NO observation-side effect). `resolveRefs` drops `message_count` (the movement rung's
durable leg — now convergence telemetry only, the #1906 posture, read by nobody in the
engine). What SURVIVES is the advisory duty: `framesWorkerAt` (the WORKER wall-clock index —
the #2047 QuietFor clock, the busy-badge distrust guard, now the hub's only map) and the
`busyFn` leg (the belt/badge input). `ObserveAssignees` answers the ABSOLUTE facts only:
Observed/Exists (the session_index membership + dead-evidence — §4's kept dead-evidence
reclaim) and Busy (the belt input during the soak).

**The stale-channel re-route (amendment 1, accepted).** Lane 2's coverage partition said
"every stale-channel workspace runs today's graph verbatim" — TRANSITIONAL: lane 3's
deletions are process-global (the v2 arms' production inputs die with the hub), so the
stale-channel branch is re-routed to the channel-down FREEZE (`stalePresenceChannels` + the
in-sweep freeze write): agentd-down + lease expiry ⇒ FREEZE (renew-in-place, the watchdog's
own lastBeat-keyed audit id — the two writers compose idempotently), never a nudge it cannot
deliver, never a wedge on a worker it cannot observe. The 2h `ChannelDownEscalation`
(origin `stale_presence`) stays the watchdog's arm. A workspace with NO channel row is the
feature-off shape, not down — its rows take the ladder honestly (the belt is the
2026-10-29 protection there). Positive evidence only: an unreadable channel consult freezes
nothing. The v3-on/publisher-off skew therefore cannot reach the ladder's quiet arms at
all: a stale channel froze the row, and a fresh channel with no rows falls to the v2 arms +
the belt.

**board_health's presence-channel age line (§3.2).** `Health.PresenceChannel` — one row per
claims-carrying workspace the health perimeter covers (both `BoardHealth` and
`BoardHealthInWorkspace`): `{workspace_id, last_beat_age_seconds, stale, agentd_instance,
sessions_published, down_escalates_at}` + the fresh/stale/never_published counts. A
claims-carrying workspace with no row counts as never_published (the flag-off shape —
reported, never itself a degraded verdict). Nil presence store ⇒ the line is absent.

**The `presence_inconsistent` alert (§2/§8.4).** The advisory plane's publisher-health
triangulation duty: when the derived busy map claims mid-turn while the authority-class
presence row publishes idle/dead, the sweep ALERTS — `board_presence_inconsistent_total{kind}`
(`busy_vs_idle` is the #2132 shape; `busy_vs_dead` the dead-evidence direction) + a warn
line naming both facts. Diagnostics only: the alert writes nothing — the belt's row veto
already decided the row. Both consult sites alert (the v3 row comparison and the v2 veto).

**The flip order, pinned (§11 lane 3, F8).** Publisher first, engine consult second,
demotions last — the rollout discipline this branch rides: lane 1's publisher flag
(`LLMSAFESPACES_BOARD_PRESENCE_PUBLISHER`) must be on and soaked before `board.ladderV3`
flips per-workspace (its coverage gate — the flag AND a fresh channel), and the demotions
(the belt's removal, the end-state §2 posture) are the post-soak owner gate (lane 4). The
deletions shipped here are the graph's structural end-state for the v2 seam; the busy
arm's soak belt is the loudly-marked temporary exception.

## The pins (born-red discipline)

**Hermetic belt suite** (`pkg/board/ladder_v3_belt_unit_test.go`, runs everywhere):
**AC1's core** — the #2132 shape verbatim: an authority-class IDLE row + the busy map saying
mid-turn ⇒ the belt is vetoed, the row takes the quiet arms (the nudge — the same first
lapse a clean park takes), no busy-only renewal recorded, no busy-class renewal source.
The belt's own shape (the no-row floor defers, `busy_belt`, busy-only); the belt's bounds
(busy cap exhausted, #2043 lapsed, #2044-capped, #2128 fresh-due-mark — every suppression
the old busy-gate carried); pi rows keep the belt; the v2 belt is a DEFERRAL (slot
survives, busy_renews counts) and exhausts at the cap.

**The hub deletion posture** (app-side, the re-pinned #2130/#2100/#2040/#2042 suites): the
production source answers NEITHER the movement delta NOR the ordinal facts, whatever frames
flow (message, tool, count bumps — `MovedSinceLastSweep`/`MovedOpaque`/`EventsAfterNudge`/
`NudgeMarkKnown` all structurally false); the frames' residue is the #2047 QuietFor clock
(asserted); the #2040 allowlist survives on the wall-clock index (management frames,
errors, turn-ends stamp nothing; worker frames stamp both identity keys); the badge/quiet
reads' purity is structural (no cursors exist to consume); a landed due-mark has no
observation-side effect (the rebaseline is gone — the masking class died with
movement-renewal); the nudger records no send-mark (the ordinal anchor is store-side).
Each re-pin carries its named reason in-file (the design's pin-survival ruling).

**Integration pins** (`pkg/board/ladder_v3_lane3_pins_test.go`, `-tags integration`, CI's
secrets lane; locally compile-verified — the sandbox has no PG server):
**AC1 e2e, the v2 leg** — the latched busy map + the published authority IDLE row ⇒ NO
renewal, NO deferral, busy_renews stays 0, the row is NUDGED at the honest first lapse,
and the `presence_inconsistent` counter climbs (`busy_vs_idle`) — the 90+min silent hold
is structurally deleted. **AC2 e2e (F8/amendment 1)** — v3-on + the stale channel + lease
expiry ⇒ the FREEZE (the `presence_freeze` audit row, `source=channel_down`, the lease
extended, no nudge spent, no wedge, the stage kept). The v2 belt's write half (the cap-loud
orbit: 3 deferral audits + busy_renews, then the quiet arms' nudge). The board_health
presence-channel line (fresh row + age; the never_published shape).

**Lane-2 pin survival (re-pinned with named reasons, the rest verbatim):**
`TestPin_V3_CoverageGate_StaleChannelRunsTodaysGraph` re-pins to
`TestPin_V3_CoverageGate_StaleChannelFreezesNeverWedges` (amendment 1 — the old pin's
"today's graph verbatim" was the transitional posture this lane replaces); the #2130
contrast arm re-keys to the RESPONSE channel (board_heartbeat — the movement-renewal that
carried it is the deleted class); `TestPin_2100B` re-pins to the deletion posture; the
#2044/#2121/#2129/#2100-R4/#2128 suites, the 16-row v3 matrix, and the fake-source seam
pins run unchanged (the suite harness never arms the belt's busy map — the quiet-arms
verdicts stand). The applyRenewTx fresh-due-mark WHERE-guard belt: untouched, its #2128
internal pin green.

## Verification

- `make fmt-check` clean; `gofmt -l` empty; `go build ./...` clean;
  `go vet ./...` and `go vet -tags integration ./pkg/board/ ./api/internal/app/` clean.
- `go test ./pkg/board/` (the hermetic belt suite + the v2 suite) green;
  `go test ./api/internal/app/ ./api/internal/config/` green (the
  re-pinned app suites — the PG-backed cases skip locally, CI runs them);
  `go test ./api/internal/handlers/` green (the lane-1 presence endpoint pins).
- gocyclo: `rc1Reclaims` 52 (lane-2 left it at 43; the freeze block added the re-route —
  under the 65 cap), no other touched function over 40.
- Mutation-verified red on the hermetic pins: removing the belt's row condition
  (`row == nil || !row.Authority`) reddens the #2132 pin (the belt would hold the
  idle-published row); removing the cap bound reddens the bounds pin; removing the
  `busyOnlyRenew` flag reddens the deferral-write pins.

## The failed first attempt (the context this round inherited)

The prior session (attempt 1, lapsed at 20:38Z) had the engine-side belt + the freeze
written but uncommitted, with the hub deletions, the health line, the alert, and every pin
still open. This round inherited that WIP verbatim (the belt/freeze code reviewed above is
its shape, completed where its comments promised), landed the deletions + the alert + the
health line, and authored the pins. r1 was the lease-lapse mid-flight (a heartbeat landed
it — the response channel renewing the claim, exactly as designed).

## The salvage round (attempt 3, the exhaustion inheritance)

The attempt above was itself deposed (exhaustion-salvage, uncommitted worktree changes
present at deposition). This round INHERITED that state — verified first, never restarted:
the WIP (the full lane-3 diff above) was found uncommitted on
`feat/0073-lane3-demotions-cleanup` at `509dfad5c`; re-verified independently before any
touch (build, `pkg/board` + app/config/handlers suites, `make fmt-check`, all green; the
three mutation checks re-run red). Rebased onto `origin/main` at `a16a240ec` — PR #2158
(lane 2) had MERGED mid-flight (squash `23c7eecf0`), so lane 3 rides current main now,
exactly the flip order §11 pins (publisher first, consult second — both landed — demotions
last, this branch). The rebase carried ONE mechanical repair: the #2151 lane-0 pins file
(landed on main after the WIP's base, `19abdd14a`) called
`newBoardTurnEndConsumer` with the deleted hub param — dropped the argument, the pins'
semantics untouched. The worklog renumbering conflict (the WIP's 1315→1322 rename) was
resolved by keeping main's landed 1321/1322 pair and dropping the local rename entirely
(main already renumbered that lane-2 worklog). Verification re-run on the rebased head:
build, vet (+integration tags), `pkg/board`, app/config/handlers suites,
`make fmt-check`, gocyclo (`rc1Reclaims` 52, `rc1PersonaClaims` 41 pre-existing on main,
cap 65) — all green. CHANGELOG [Unreleased] entry added (the lane-3 cluster).

## r2 — the CI secrets-lane re-pins (2026-12-06)

The first CI run of the integration pins (the sandbox has no PG; CI's secrets lane is
their only executor) reddened FIVE legacy pins the salvage round had believed "run
unchanged" — each re-pinned with its named reason, the discipline the design's
pin-survival ruling demands:

1. `TestPin_Lease12_BusyMidTurnNeverWedges/busy_clears,...` — the belt's semantics
   rewrite the sub-test: the busy window now DEFERS with the nudge slot SURVIVING (the
   renewal that closed the episode is gone), and the post-turn silence lands the wedge
   verdict ON THE SURVIVING SENTINEL (the R3 re-nudge loop is deleted — no fresh
   episode, no re-climb). Re-named "the surviving sentinel owns the post-turn silence";
   the first sub-test's comments re-keyed (deferrals, not renewals) with its assertions
   unchanged (still green: stage held, claim kept, no wedge, no re-nudge).
2. `TestPin_Lease3_WedgeVerdictFailsAndRearms` — the wedge evidence string: the v2
   silence verdict is the heartbeat floor now ("no post-nudge heartbeat response (the
   v2 silence verdict; the store-native ordinal is the v3 consult's)"), not the deleted
   ordinal arm's "no session events after the sentinel".
3. `TestPin_LeaseEvents_RenewalCarriesItsRung/busy-gate` — the busy rung projects
   `busy_belt` now (the deferral's freeze write projects one renewal-class event naming
   its source — the operator's "why was this alive" survives the demotion).
4. `TestPin_LeaseEvents_WedgeCarriesEvidenceAndPostCommitState` — the same evidence
   re-key as (2), at the sink.
5. `TestPin_V3_R1Quantum_WindowOnlyWhenChannelFresh` — the flag-off leg inherited a
   STALE channel from the leg above, and the lane-3 re-route is PROCESS-GLOBAL (the
   freeze is not flag-gated): the v2 sweep FROZE the row, no nudge was armed, the
   heartbeat read the advisory shape. Re-pinned as BOTH halves: (a) stale channel under
   the v2 flag ⇒ the freeze (the `presence_freeze` audit row, source=channel_down, the
   claim renewed in place, no sentinel armed — the re-route's flag-independence is now
   ITSELF pinned); (b) fresh channel + flag off ⇒ the nudge rung arms the slot and the
   response renews for the FULL lease (the parity pin, restored). `freshChannel` helper
   added beside `staleChannel`.

The run's only other board-side noise was the pre-existing sink-panic containment
exercises (intentional injections). All five re-pins verified compile+vet
(-tags integration) locally; the hermetic belt suite and the app suites stay green.

## r3 — the app-side wiring pins' first real run (2026-12-06)

The r2 push exposed the app-side secrets-lane group
(`-run 'TestPin_2130|TestPinLeaseLiveness|TestIntegrationLeaseLiveness' ./api/internal/app/`)
— an invocation the r1 run never reached (it died in pkg/board first). Three failures, each
a salvage-round re-pin that had never executed (the sandbox has no PG; the group is
PG-gated, not integration-tagged):

1. `TestPin_2130A_ProductionSourceAnswersNoRenewalFacts` — the quiet-clock baseline read
   `QuietFor` after a BARE `ObserveAssignees`, but the deleted first-observation baseline
   was the old stamp writer: the wall-clock index is FRAME-stamped now. The baseline is
   seeded with one frame batch (the named reason rides the edit).
2. `TestPin_2130_AnsweringWorkerRenewsOnResponseChannel` — the post-sweep assertions were
   the movement-renewal world's shape (the renewal cleared the sentinel). The response's
   renewal is now asserted at the HANDLER's write (the slot consumed, the lease future),
   and the re-lapse sweep pins the honest quiet arms: a FRESH sentinel (nudge count 2),
   never a movement renewal eating it.
3. `TestIntegrationLeaseLiveness_ProductionWiring_FramesDoNotRenew_ResponseChannelDoes` —
   two salvage bugs: the setup's `board_config_defaults` INSERT used `ON CONFLICT (id)`
   (the table's PK is (user_id, key) — SQLSTATE 42703), and the loop's rounds would have
   wedged at round 2 (each round's armed slot + no answer is the silence verdict now that
   the movement renewal no longer closes episodes). The loop is restructured to the honest
   graph: each window the frames renew nothing, the sweep's sentinel challenges, and the
   worker answers on the RESPONSE channel — the renewal is the response arm's write every
   round; the renewal-event count stays zero (the #2132 class is gone end-to-end).

Local re-verification on the fixed head: fmt-check, build, vet (+integration),
`pkg/board` + app suites green. The pkg/board integration suite (r2's run) was already
green — the five r2 re-pins held.

r4 (same round, the flake the r3 fix exposed): the 2130A quiet comparison needs its
observation gap — the frame-seeded baseline is read nanoseconds from its stamp, so the
refresh's quiet (the SQL-time gap to the LAST stamp) compares LARGER, not smaller. The
deleted baseline used to buy that gap with the observation→frames SQL time; the re-pin
restores it with a bounded 25ms sleep between the baseline read and the silent turn.

r5 (the flake the r4 sleep still carried): the sleep landed AFTER the baseline read — the
duration freezes at capture, so the margin never applied (CI: "700µs is not less than
952ns", twice). The sleep moved before the read.

## Review round 1 (the bounce's findings, 2026-12-06)

- **major — the 2130A quiet comparison's timing margin** (criterion 2): a 25ms margin
  racing the refresh-read's trailing SQL (seedLivenessSession + ObserveAssignees) under
  `-race` on loaded runners is a FLAKE, and a flaky pin gates nothing. The deterministic
  shape: the baseline is provably stale (sleep BEFORE the read, ≥25ms), and the refresh
  read rides WITH the tool-call frames — NO SQL between the stamp and the measurement,
  so quietAfter is in-process-µs against a structurally-≥25ms baseline. Four-plus orders
  of margin by construction, not by luck.
- **minor — the v2 belt consult gates on o.Busy** (reconciler.go): a not-busy observation
  owed the presence store a per-victim consult it could never use; the veto question
  exists only when the map claims mid-turn. The alert trigger (o.Busy && rowVeto) is
  byte-identical inside the gate.
- **minor — the worklog's missing r5 note** (this entry).
- **minor — the "the fix.s promise" typo** in the Lease12 sub-test 3's comment (a sed
  artifact from the r2 comment pass) — fixed to "the fix's promise".

Re-verified on the fixed head: fmt-check, build, vet (+integration), `pkg/board` +
app suites green; the review's own CI re-run is the PR's.
