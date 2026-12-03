# Worklog: #2130 — tighten reaction semantics: zero-tool-call silent turns reach the quiet arms on the first sentinel

**Issue:** [#2130](https://github.com/lenaxia/LLMSafeSpaces/issues/2130) (owner ruling 2026-12-03, live evidence = probe B on deployed v0.44.20)
**Branch:** `fix/board-2130-reaction-tool-evidence` (off `origin/main` @ ef8f7a85f)
**Worktree:** `/tmp/opencode/2130-reaction-wt` (isolated, the repo's lane convention)

## What this lane is

Probe B (`tsk-robust-harvest-slogs`, worker blunt-pamphlet-restricts —
`reports/evidence/tsk-spherical-factory-generates/post-deploy-ladder-probes-v0.44.20.md`)
showed the non-responder's chain running 1h50m20s park→wedge where one measure
window (~10-20m) is the design bound:

- 06:08:13 NUDGE 1 → message delivered → SILENT TURN 06:08:13.978–06:10:03.331
  (transcript-verified: zero tool calls, no board_heartbeat, "emitted only its
  internal reasoning + one closing text part")
- 06:18:13 REACTION RENEW — "the nudge-started turn's session events
  (turn-start/parts) read as post-sentinel reaction" → ladderRenew +45m
- 07:03:13 (the 90m #2043 lapse arm finally arming) → NUDGE 2 → 07:13:33 WEDGE.

The mechanism: a delivered nudge AUTO-STARTS the claimant's turn (the harness
admits the message and opens a turn even for a worker that will make zero tool
calls), and everything that turn emits — the turn-start MESSAGE_STARTs (the
delivered prompt's user-message shell + the assistant shell), the model's
reasoning/text PART events, the message_count bumps (the platform's own
delivery + the silent turn's assistant message) — stamped the hub's
`framesWorker` index and/or moved `message_count` past the send-mark snapshot,
so `EventsAfterNudge` (and, equally, `MovedSinceLastSweep`) read TRUE at the
+10m re-entry: the ladder renewed the row on the harness's own echo of the
sentinel. Total silence never wedged on the first sentinel; the #2043 lapse
arm was the only bound.

Owner ruling 2026-12-03: tighten — "a turn that makes zero tool calls and
sends no reply must not count as reaction; message-only non-response reaches
the quiet arms on the first sentinel."

## The fix (one seam, one new evidence class)

`api/internal/app/board_liveness.go` only — the engine (`pkg/board`) is
unchanged (its arms consume the observation facts; the facts themselves are
what was lying):

- **`reactionStampsEvidence`** — the #2130 reaction allowlist: PART events
  carrying a `Part.Type == PART_TYPE_TOOL`. A real tool call is the
  seam-level observable of every genuine reply the board can name — the nudge
  contract's own first move (board_heartbeat, itself a tool call), a board
  write (move_stage/verdict/criteria), send_message, any MCP tool. New
  `framesTool` stamp map (both identity keys, the same global counter — one
  clock domain with the movement classes, so the mark's ordinal comparison
  stays valid).
- **The ordinal answer** (`ObserveAssignees`): `EventsAfterNudge =
  toolStamp > mark.frameStamp`. Turn-start shells, non-tool part streaming,
  and the DB count delta are message-only — never an answer. The mark's
  `message_count` snapshot is RETIRED (`markNudge` loses its SELECT — one DB
  round-trip per nudge saved): the platform's own delivery lands the sentinel
  as a user message and bumps that count (the silent turn's assistant message
  bumps it again), so the delta could never distinguish an answer from the
  echo. `message_count` keeps its MOVEMENT role for rows with no live
  sentinel — there a delta is honest renewal evidence (#2100's baselined leg,
  its pin unchanged).
- **Episode-scoped movement**: while the row carries a live sentinel
  (`AssigneeRef.NudgeID != ""` — the engine passes it per victim whether or
  not this process holds the mark, so the scoping holds on every replica),
  `MovedSinceLastSweep` is the TOOL-class delta since the cursor, not the
  general worker-class delta — the auto-started turn's message-only frames
  cannot renew through the movement arm either (probe B's renewal was
  reachable from BOTH facts; tightening only the ordinal one would have left
  the orbit intact via movement). Cross-replica shape: mark not held + no
  tool evidence → the row falls to `!NudgeMarkKnown` → the engine RE-NUDGES
  (a fresh sentinel, latest-only benign — never a renewal, never a wedge on
  an unmeasured silence; the existing NudgeMarkKnown discipline). Rows with
  NO live sentinel keep today's semantics exactly — the #2040/#2100
  movement allowlist is untouched (a streaming text-only worker still renews
  when no sentinel is positioned; the busy-gate renews a mid-turn session at
  its own rung, unchanged).
- **`Rebaseline`** gains the tool leg (mirrors the observe arithmetic); the
  cursor and prune carry the new stamps.

Contract + spec amended: `pkg/board/liveness.go` (the ordinal question is now
"did the worker ANSWER — reaction-class evidence, a real tool call";
"even a thinking model emits a turn-start" is superseded — the harness emits
it for every delivered nudge, which is the defect), and
`reports/specs/seamless-lease-design.md` (ladder step 3 + the ordinal-question
bullet carry the #2130 amendment; the #2043 lapse arm stays the documented
backstop for sources that cannot classify beyond turn-start).

## Interpretation note (for the reviewer)

The story/issue phrasing enumerates the answer forms as "(tool call or
message part)". At the seam both reduce to the TOOL-part class: a message
reply the board can observe IS a tool call (board_heartbeat / send_message /
board writes), while pure message-part streaming (reasoning + the closing
text part) is exactly probe B's "message-only non-response" — counting it
would keep the 1h50m orbit. The born-red end-to-end pin encodes the B shape
verbatim (turn-starts + reasoning/text parts + count bumps, zero tool calls)
and asserts the wedge; the no-regression pin encodes the ruling's own renewal
case ("a genuinely reacting worker (real tool call)").

## Pins (`api/internal/app/board_2130_pins_test.go`, born-red on pre-fix main)

- **2130-A** `TestPin_2130A_TurnStartAloneIsNotReaction` — the silent turn's
  full frame shape + count bumps after the sentinel: `EventsAfterNudge`
  FALSE (pre-fix TRUE); a TOOL part after the mark: TRUE.
- **2130-B** `TestPin_2130B_EpisodeMovementIsReactionClass` — episode live,
  mark not held: message-only movement FALSE (pre-fix TRUE, the
  movement-flavored orbit); no episode: the same frames ARE movement
  (regression guard); episode + tool call: movement TRUE.
- **2130** `TestPin_2130_SilentWorkerWedgesWithinOneMeasureWindow` — the
  incident end-to-end (real engine + production hub + production nudger):
  claim → silence → sweep 1 NUDGES → the silent turn's frames → re-entry
  sweep → `stage=failed`, `pending_origin=escalated`, claim cleared
  (pre-fix: `in_progress`, renewed, the 1h50m shape).
- **No-regression** `TestPin_2130_ToolCallWorkerRenewsNoRegression` — the
  tool-answering worker: re-entry sweep renews (in_progress, sentinel
  cleared, lease extended). Green pre-fix AND post-fix.

Stale pins flipped (each annotated with the #2130 reason):
`OrdinalAnswerBothLegs` (the MESSAGE_START leg and the DB-count leg now
assert NOT-reaction, with a TOOL-part contrast leg added),
`OrdinalLegIsWorkerActivityOnly` (the reaction fixture now carries the typed
TOOL part), `ProductionWiring_ToolStartFrameRenews` (fixture corrected to
the production frame shape — the tool-call frame carries `Part.Type=TOOL`).

## Verification

- Born-red measured on pre-fix sources (three BORN-RED assertions fail
  exactly as the probe evidence describes; the no-regression pin green
  pre-fix by design).
- `go build ./...`, `go vet` clean; full `api/internal/app` suite green
  (49s, local PG 15.6 on the default test DSN); full `pkg/board`
  integration suite green (59s, `-tags integration`); `make fmt-check`
  clean.

## Rejected alternatives

- **Tighten the MOVEMENT allowlist globally (tool-parts only everywhere)**:
  kills the text-only working worker (the writing/analysis personas — a
  turn that streams prose but calls no tools would never read as moved and
  would be nudged/wedged mid-work). The scoping must be the episode, not
  the class.
- **Post-delivery count re-snapshot for the DB leg** (anchor the mark after
  the platform's own write): the silent turn's assistant message lands
  after the re-snapshot too — the count cannot distinguish echo from answer
  at ANY anchor; the leg is message-only by nature, so it loses reaction
  authority entirely.
- **Keep the DB leg for stream-less replicas** (wrongful-wedge worry for a
  tool-working worker observed by a replica with no frames): the count
  bumps identically for the silent turn — keeping it re-arms the exact
  orbit this lane closes. The genuinely reacting worker is covered by the
  response channel (hbAfterNudge — row timestamps, replica-independent, the
  nudge prose's first instruction) and by the busy gate mid-turn; a
  heartbeat-less, gate-blind, stream-less reacting worker was already
  unobservable pre-fix on the count leg's own terms.
- **Engine-side tightening** (new facts / new arms in `pkg/board`): the
  engine's case order already consumes the tightened facts correctly; the
  classification is harness knowledge (what a tool call looks like), which
  is the hub's job by design.

## Review rounds (AI reviewer, PR #2131)

- **Round 1** (head ad52fe23e): APPROVED with two advisory findings —
  (1) docs-truth: the probe-B evidence file lived only in the
  workspace (/workspace/reports/evidence/…), not in the repo, so the
  1h50m20s justification chain was unciteable — REMEDIATED: the
  evidence extract is committed at
  `reports/evidence/tsk-spherical-factory-generates/post-deploy-ladder-probes-v0.44.20.md`
  (the citation paths in the PR body/worklog/CHANGELOG now resolve);
  (2) style: `markNudge` kept the vestigial `ref` param after the
  message_count snapshot's retirement — REMEDIATED: param dropped,
  all callers updated (newBoardNudger + both test files).
  The reviewer also EXPLICITLY ADJUDICATED the interpretation note:
  "the PR's reading is correct" — the issue's acceptance pin is
  unsatisfiable under the message-parts-as-reaction reading (probe B
  emitted reasoning + a closing text part, so counting message parts
  renews it and the 1h50m orbit survives); at the seam the
  enumeration collapses without loss (every observable message reply
  IS a tool call).
- **Round 2** (reviewed at ad52fe23e, CHANGES_REQUESTED): one blocking
  finding — test-integrity: the pins had NO CI lane (ci.yml's -short
  job runs no Postgres, so the harness skips them; the only PG lane —
  secrets-integration.yml — filtered its api/internal/app step to the
  #1959c phrase-bounce pins only). The reviewer independently
  hand-verified all four pins pass against a disposable PG 16 (bounded
  execution evidence), and re-adjudicated the interpretation note
  ("the PR's TOOL-only reading is correct"). REMEDIATED: a dedicated
  lane step runs the WHOLE lease-liveness family with -race
  (`TestPin_2130|TestPinLeaseLiveness|TestIntegrationLeaseLiveness`,
  no build tag — the pins are PG-gated only), and the lane's
  changes-gate now matches `^api/internal/app/` (previously absent —
  app-touching PRs skipped the lane entirely). The two round-1
  advisories were already remediated on the r1 head (re-applied after
  a git-layer rollback ate the first remediation commit; the reviewer
  reviewed the pre-remediation head, hence "still-open" statuses).
- **Round 3** (reviewed at 36217de31, CHANGES_REQUESTED): test-integrity
  still open (the r1 head predated the lane wiring) + a docs-truth
  finding on this worklog's review record (the superseded entry
  claiming a round-2 approval of the rolled-back first-remediation
  head — no such review exists in the PR record).
- **Round 4** (reviewed at 89c5be865, APPROVED — verdict: approve):
  the lane wiring verified structurally AND by execution (the exact
  lane command run against a disposable PG 16, green, race-clean;
  the changes-gate demonstrably fired on this PR); both round-1
  advisories re-verified FIXED; the worklog-record advisory (the
  superseded entry) remediated in the follow-up docs-only commit
  (this head) — the false entry deleted, the accurate
  CHANGES_REQUESTED record retained.
