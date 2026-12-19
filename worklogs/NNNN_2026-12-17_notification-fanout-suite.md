# Worklog: the notification/fan-out suite (tsk-able-mosaic-pearls)

The owner directive 2026-12-16 — "what about notifications?" — asked
the question the #2311 surface's landing left at the PIN level: the
subscription/fan-out surface shipped with per-mechanism pins, but its
BEHAVIORAL guarantees were untested AT THE SUITE level. Do story events
wake the containing epic's AND project's subscribers (the fan-out)?
Does the dedupe hold — one wake per event despite overlapping edges?
Do the wakes CARRY the identity needed to act? And the failure modes —
the missed wakes, the duplicate wakes, the subscriber-side starvation —
the 2026-12-15 notification-gap class. This landing is that suite: ONE
suite at the subscription surface, harness-agnostic (the subscriber
sits behind the `boardV1Sender` seam; NOTHING forks per harness).

## Salvage provenance (honesty first)

This lane's prior attempt(s) reached the attempt cap deposing
in-flight work. What was inherited, verified, and what changed:

- **Inherited**: an untracked 1236-line
  `api/internal/app/board_subscription_wake_surface_test.go` in this
  task's worktree (branch `test/notification-fanout`, off
  origin/main @ 33fbbe09c — main had NOT moved; verified
  `git rev-list --count HEAD..origin/main` == 0). The file compiled
  and passed against the established
  `board_subscription_matcher_test.go` posture (miniredis + the REAL
  matcher, the REAL boardsubwake outbox, the REAL flip latches, the
  REAL wake worker; only the registry `fakeMatcherDB` and the
  delivery seam `wakeFakeSender` faked) — first-hand verified.
- **The SALVAGE HANDOFF pointer was cross-wired**: it named
  `test/send-settle-totality` / PR #2403 — verified to be a DIFFERENT
  lane's suite (tsk-modest-wolfhound-indicates, the B1 send/settle
  totality battery; nothing on that branch touches subscriptions).
  The untracked suite in this worktree is this lane's actual salvage;
  it was inherited, not restarted.
- **Changed (this attempt)**: four determinism defects in the
  inherited suite's async-arm assertions, caught by `-race` (a data
  race) and by flake-rate measurement — the suite as inherited was
  green solo but 4/10-flaky under `-race` and carried one actual
  data race. Each fix is a test-only ordering repair; no production
  code changed on this lane.

## What lands

`api/internal/app/board_subscription_wake_surface_test.go` — 8 test
functions, 67 top-level+subtest runs (8 top-level + 59 subtests:
45 matrix cells + 5 BodyIdentity + 3 DedupeStorms + 3 MissedWakeArms
+ 3 SubscriberSideArms), against the documented semantics
(design 0076 §3/§5/§6/§7/§8; spec 000050's flag-not-a-stage episode;
the D6 wake's #2365 shape):

1. **`ClassMatrix`** (deliverable 5) — the full class matrix:
   the event kinds (`stage_changed` / the pending_input
   literal-classified `stage_changed` / `done` / `failed` / the D6
   `session_hung`) × the edge topologies (direct / containing /
   overlapping) × the subscriber counts (zero / one / many) = 45
   cells. Every subscriber-bearing cell asserts: the wake set is
   EXACTLY the subscribed set (no stranger wakes), each subscriber
   wakes EXACTLY ONCE, EVERY record carries the story's full identity
   field-by-field (`requireWakeIdentity` — deliverable 3), the
   mint/dup expvar arithmetic (one CREATED mint per subscriber; the
   overlapping arms' collapsed mints are the counted dups), the
   edge-survival contract (terminal sweeps the STORY's edges only —
   the epic's and project's edges are not the story's to delete;
   non-terminal sweeps NOTHING; the D6 hang's edge survives so a
   persistent hang re-wakes next window), and the delivery leg (ONE
   POST per woken subscriber). The zero-count cells assert the
   no-subscriber cost: ONE indexed consult, nothing minted.

2. **`PendingInputEpisode`** (000050 semantics) — the flag-set row
   (`pending_input_flag`) is ACKED UNREAD at ZERO consult cost (the
   closed story vocabulary carries no pending_input event name); the
   episode's subscriber-facing wake lands on the EXIT's move_stage
   carrying the story identity; and the matcher's classification
   CONTRACT for a move_stage row whose resulting_stage is the
   pending_input literal is pinned separately (a stage_changed wake
   naming pending_input, non-terminal — the edge survives so the
   resume wakes). A story awaiting human input is quiet BY CONTRACT;
   the answer wakes.

3. **`FlatOnlyBornRed`** (deliverable 1's born-red control) —
   reproduces the #2311 incident's root cause in-test: a
   `flatOnlyConsultDB` wrapper resolves the DIRECT entity's edges
   only; the same event over the same edges wakes the direct
   subscriber while the containing-project subscriber STARVES (zero
   records) — the defect the fan-out pin exists to catch — while the
   REAL consult (harness A) wakes both, each carrying the story's
   identity.

4. **`PerEdgeKeyingBornRed`** (deliverable 2's born-red control) —
   the naive per-edge record keying is rejected AT THE DOOR: the
   outbox VALIDATES the `{subscriber}:{eventID}` key shape (the
   duplicate class cannot even mint — the rejection names the
   canonical contract), and a per-edge caller forced through the
   canonical key degenerates to the single-insert dedup: THREE mints
   for three edges, created ONCE, dups twice, ONE record.

5. **`DedupeStorms`** (deliverable 2 + 4) — three storm arms:
   the mint-level redelivery storm (the SAME event id republished 5×
   through the matcher over overlapping edges → ONE record per
   subscriber, every collapsed re-mint a counted dup — 18 dups,
   arithmetic asserted), the terminal redelivery after the sweep (a
   done event replayed post-sweep: no edges left AND the mint dedup
   hold — still one record per subscriber), and the worker's
   last-mile retry storm (3 mid-record crash resets → 3 honest
   at-least-once re-POSTs, EXACTLY ONE landed message — the #2257
   boundary key; the landing is what dedupes).

6. **`MissedWakeArms`** (deliverable 4) — three missed-wake modes
   against the documented semantics (design 0076 §3 "a lost wake is
   recoverable, a blocked board write is not"; §7's loud TTL):
   the bounded hand-off's overflow (the drainer held INSIDE its
   consult, 257 events flooded: exactly ONE drop — the channel held
   256 — the drop is LOUD (warn + expvar), the wrapped SSE/bus leg
   saw EVERY event (byte-first in time — the plane never starves
   behind the matcher), the dropped event's wake is truly lost (not
   deferred), and the NEXT event on the entity re-arms the wake); the
   consult failure (ONE event's wake drops loudly, the drainer never
   wedges — the recovered consult wakes); the TTL expiry (a past-TTL
   pending record terminalizes expired — LOUD warn + expvar, never a
   silent drop, the #1844 class — and the subscriber's EDGE survives:
   the next event delivers fine).

7. **`SubscriberSideArms`** (deliverable 4) — the subscriber-side
   modes: the busy subscriber (a blocking `Send` at its turn
   boundary: the queue-wait IS the wake-up — NOTHING books while the
   POST waits, no attempt burned, no timeout layered on the wait, a
   second pass NEVER double-POSTs (the in-flight mark + the attempt
   lease), and the release lands exactly ONE message); the rate bound
   (a subscriber past its 60/h whole-burst budget is skipped WITHOUT
   burning an attempt — the record stays due — and a fresh budget
   delivers: the storm amortizes, it never drops); the D6 re-wake
   cadence (session_hung is NOT terminal — the edge survives every
   hang wake, two windows = two wakes, each carrying the hang facts
   on the detail line — never silent after the first notification,
   the 2026-12-14 incident's shape).

8. **`BodyIdentity`** (deliverable 3's last mile) — for every matrix
   kind, the DELIVERED body is parsed (never substring-matched): the
   `agentmessage-v1` sentinel's typed payload json.Unmarshal'd and
   field-asserted (mode `board-wake`, entity kind, the agent-facing
   short id, the stable event id, from/to, the actor
   kind/session block) and the prose asserted to state the story,
   the transition, the actor, the advisory contract, the redelivery
   rule, and — for the D6 wake — the verbatim detail line (the
   session identity + the hang facts, no board read). A wake that
   lands but cannot be acted on is the identity-less class's other
   half.

ONE implementation, harness-agnostic: no pi/opencode imports, no
per-harness fork — the adapters own that translation (the REV-2
architecture rule); the suite pins the SURFACE.

## Salvage-inherited defects fixed (test-only, ordering)

The inherited suite's async arms had FIVE ordering defects — four
caught and fixed in the salvage pass, the fifth surfaced in THIS
attempt's re-verification leg of the pushed head (the salvage pass's
own 10/10 `-race` run had missed it: the flake window is narrow, and
the matrix cells' hole sat behind the storm arm's fix, not inside
it). All five are flake/race classes in the TEST, not in the
production surface; each was reproduced first-hand, fixed, and
re-measured:

1. **A data race** (`-race` caught it): `FlatOnlyBornRed` read
   `flatOnlyConsultDB.lastDirect` unlocked behind an
   `awaitConsults` anchor — the wrapper sets the field under its
   mutex AFTER the inner consult the anchor observes; the two
   observables are unordered. Fix: a locked `lastDirectRows()`
   accessor read behind `require.Eventually` (the wrapper's own
   observation is the anchor). Pre-fix: intermittent FAIL +
   `WARNING: DATA RACE`; post-fix green.
2. **The mint-level storm's dup arithmetic raced the drainer**:
   `requireRecordCount(2)` settles on publish 1's records (both
   subscribers already exist) while publishes 2–5 are still queued —
   the `dups == 18` assert then reads early. Fix: a barrier event (a
   classified event on an EDGE-LESS entity) after the storm; the
   serial drainer reaches the barrier's consult only after ALL five
   handles completed, so the record/dup arithmetic is ordered
   (`awaitConsults(redeliveries+1)`).
3. **The pending-input episode's zero-consult assert was
   vacuous-green**: `awaitConsults(consults0)` waits for
   `>= consults0` — trivially true before the drainer picks the
   event up — so the `consults == consults0` equality could pass
   with the event unprocessed. Fix: the same barrier pattern —
   publish a real classified event on task-2 (no edges) after the
   flag-set, await `consults0+1`: the flag-set's handle completed
   (serial drainer), so `consults == consults0+1` proves the
   unlisted action consulted ZERO (a regression consults →
   `consults0+2` → red), and the no-record assert is honest.
4. **The consult-failure arm's warn assert raced the counter**:
   `boardSubHandleFailures.Add(1)` and the warn are adjacent lines
   on the drainer goroutine — the Eventually on the counter could
   observe it between the two, then read zero warns. Fix: the warn
   is the anchor (`require.Eventually(warnsContaining("consult
   failed") > 0)`); the counter read behind it is then final.
5. **The class matrix's dup arithmetic raced the drainer (found in
   THIS attempt's re-verification of the pushed head)**: the matrix
   cells' mint/dup delta asserts ran behind `requireRecordCount`
   alone — which settles on the FIRST mint (the overlapping
   subscriber's record exists) while the SAME subscriber's remaining
   edge mints (the collapsed, counted dups) were still in flight;
   under `-race` load the `dups == 2` assert read early (a
   full-suite `-count=5 -race` run reproduced it:
   `ClassMatrix/pending_input …/overlapping/one` red on the dup
   delta, delta 1 ≠ 2). The salvage pass had fixed this class for
   the STORM arm (defect 2) but the matrix cells kept the
   unanchored shape — the prior suite-level "10/10 `-race`"
   verification number was premature (that run happened to pass).
   Fix: the SAME barrier pattern applied to EVERY matrix cell — a
   classified edge-less entity event (`evt-barrier` on task-2)
   published after the matrix event, `awaitConsults(2)`: the serial
   drainer reaches the barrier's consult only after the matrix
   event's FULL handle (all the per-edge mints, the terminal
   sweep), ordering the record set, both deltas, and the survival
   asserts for every cell (the zero arm's separate `awaitConsults(1)`
   folded into the same anchor). The mutation table's discrimination
   is untouched: every mutated site's red path still triggers after
   the barrier settles (the consult still runs under mutation A;
   the sweep still fires under mutation E; the deltas still
   mismatch under B2/C).

The worker-side arms needed no fixes: `boardWakeWorker.pass` is
fully synchronous (expiry + delivery + sweep complete before it
returns), so its trailing asserts are already ordered.

## Assumptions (rule 7) and their validation

| # | Assumption | Validation |
|---|---|---|
| 1 | The suite's helper posture (`fakeMatcherDB` registry + `wakeFakeSender` seam + REAL matcher/outbox/latches/worker) is the established `board_subscription_matcher_test.go` shape — no new fakes needed | The inherited file compiled and vetted against the sibling helpers with ZERO new fixtures; every referenced helper verified present first-hand |
| 2 | The matcher's drainer is SERIAL (one goroutine) — the consult-count barrier pattern is a sound ordering anchor | design 0076 §3 ("single drainer goroutine") + `board_subscription_matcher.go` drain() verified; the barrier arms are deterministic 20/20 solo + 10/10 `-race` |
| 3 | The bounded hand-off's capacity is 256 (the overflow arm's 257-event flood drops exactly one) | design 0076 §3 ("hand-off channel (256, drop-loud on overflow") + the arm asserts exactly ONE drop first-hand |
| 4 | The suite is harness-agnostic (the ONE-implementation rule) | No pi/opencode imports anywhere in the file; the delivery seam is `session.V1Sender`-shaped (the `boardV1Sender` seam), verified by grep |
| 5 | The full `internal/app` package stays green alongside the new suite (no expvar cross-talk: the suite reads the global counters as DELTAS within each cell) | No pre-existing test reads `boardSub*`/`boardWake*` counters at all (grep); full package 4× verbose green on this head (51s each) |
| 6 | The SALVAGE HANDOFF pointer's branch/PR (test/send-settle-totality, #2403) holds no work for this lane | `gh pr view 2403` verified: a different task's suite (tsk-modest-wolfhound-indicates); the branch's only commit touches `tests/harness/sendsettle` — the real salvage was the untracked file in this worktree, inherited |

## Born-red (the acceptance criterion: each named class reddens its own pins)

Mutation verification on a scratch worktree from this head (never
committed; the production code reverted after each mutation), with the
LANDED (fixed) suite file:

| Mutation (production edit) | Red | Green (the discrimination) |
|---|---|---|
| **A — the flat-only class**: the matcher's hierarchical fan-out disabled (`if false` on the `mintPropagation` gate — the #2311 consult shape) | ALL 20 containing/overlapping matrix cells (5 kinds × 2 topologies × one/many), `FlatOnlyBornRed` (its real-world half starves the project watcher), the storm's 2 subscriber-bearing arms — 25 failing subtests | every direct-topology cell, both zero arms, `PendingInputEpisode`, `BodyIdentity`, `PerEdgeKeyingBornRed`, `SubscriberSideArms`, `MissedWakeArms` — the suite pins the FAN-OUT, not just "something broke" |
| **B — the duplicate class, boundary**: the outbox's `{subscriber}:{eventID}` key-shape validation removed | EXACTLY `PerEdgeKeyingBornRed` (the naive per-edge key mints — the rejection is gone) | every other test — the boundary contract is pinned precisely |
| **B2 — the duplicate class, single-insert**: `mintScript`'s exists-guard removed (every mint inserts) | the 10 overlapping matrix cells (all 5 kinds × one/many), `PerEdgeKeyingBornRed` (b), the mint-level storm arm — 14 subtests | direct/containing cells (one edge per subscriber there — nothing to collapse), all non-dedupe arms |
| **C — the identity-less class**: `shortIDFor` returns "" (the short id never rides a mint) | every identity-asserting test red — `ClassMatrix`, `PendingInputEpisode`, `FlatOnlyBornRed`, `DedupeStorms`, `SubscriberSideArms`, `BodyIdentity` (the field-by-field pins do their job) | (none — identity is asserted on every minted record, by design) |
| **D — the silent drop**: the overflow's warn removed (drop stays, LOUDNESS gone) | EXACTLY the overflow arm ("the drop is LOUD (warn)") | the other two missed-wake arms |
| **E — the sweep over-reach**: the terminal sweep fired on EVERY classified event (`if cls.terminal` → `if true`) | 18 subtests red on "non-terminal transitions sweep NOTHING" + the episode/storm/D6 arms (edges must survive) | the terminal cells' own sweep asserts |

The suite discriminates each named class — born-red is per-class
precision, not incidental redness.

## Verification (first-hand, this head)

- `go vet ./internal/app/` clean; `gofmt -l` clean on the file.
- The suite: `go test ./internal/app/ -run TestBoardSubscriptionWakeSurface
  -count=1` → `ok … ~1.8s` — 20/20 solo non-race runs, 6/6 batch
  non-race.
- The RE-VERIFICATION leg (on the pushed head bb7b6196d, before the
  fifth fix): the full suite `-count=5 -race` reproduced the
  matrix-cell flake once (`ClassMatrix/pending_input …/overlapping/one`
  — the dup delta read 1, expected 2); the isolated `ClassMatrix`
  filter `-count=3 -race` green (the flake needs the full suite's
  load plus the settled-on-first-mint window — an ordering hole,
  not a rate failure).
- The suite post-fifth-fix: `-count=1` → `ok … ~1.7s`; 20/20 solo
  non-race; `-count=5 -race` green and `-count=10 -race` green (the
  number the salvage pass had claimed, now actually true); the full
  package `go test ./internal/app/ -count=1` green in 51s.
- The full package: `go test ./internal/app/ -count=1 -v` → `ok … 51s`,
  4 consecutive verbose greens (one earlier full-package FAIL
  reproduced only while a SECOND `go test` process ran concurrently
  (mutation verification) — a load-induced 3s-Eventually starvation,
  not reproducible in 12+ solo runs; noted per rule-5 honesty).
- `go test ./internal/services/boardsubwake/` green (untouched by this
  lane; re-run for the boundary).
- The scratch worktree was removed after the mutation leg
  (`git worktree remove --force`).

## The collision + the CI leg (honesty first, again)

While this attempt's re-verification was running, the platform
respawned the task's worker session (the row's failure_count ticked at
12:19:26Z; the new session surfaced ~12:20) — and BOTH sessions fixed
the same CI-caught flake class in the same worktree, concurrently:

- **The first head's CI (run 50050300068, bb7b6196d) failed on exactly
  the ordering holes**: `Test (-short)` red on
  `ClassMatrix/stage_changed/overlapping/one` (the dup delta),
  `Test (full, -race)` red on
  `ClassMatrix/session_hung/overlapping/many` (the minted delta) AND
  on the PRE-EXISTING `TestBoardWakeWorker_DeadSubscriberDropsLoudly`
  (both the `subscriberDrops` counter and the warn read ZERO with the
  record's terminal already visible — the detached delivery
  goroutine's chain is Drop → edge delete → warn, and the sibling
  test file's trailing immediate reads race it under load).
- **The collision**: this attempt's uncommitted barrier edit vanished
  mid-session (reverted by the sibling's working-tree writes), then
  re-appeared inside the sibling's own uncommitted fix — the surface
  file gained BOTH the barrier (kept) and a `require.Eventually` on
  the mint/dup deltas; the matcher file gained a warn-anchor
  `require.Eventually` (its `dropped` read left immediate — CI had
  PROVEN that read can see zero; incomplete). Resolved by adopting
  the UNION: the barrier + the delta-Eventually (no masking — the
  condition is the exact final state), the warn anchor, and the
  `dropped` read moved BEHIND the warn (warn-visible ⇒ the edge
  delete already ran). Committed as 4dea88733 with the collision
  documented; the docs-only 25598685b's message had narrated the
  barrier ahead of its tree — the code leg landed here.
- Post-union verification: the subscription+worker families
  `-count=5 -race` green; the full package solo green (51s); vet +
  gofmt clean.

## Deliberately not done here

- The REST/MCP subscription SURFACE pins (route dispatch, guards, SDK
  parity) — design 0076 §11 assigns them to the surfaces story
  (tsk-dapper-council-supports); this suite owns the BEHAVIORAL
  semantics at the app seam.
- The live-workspace e2e leg (BoardSuite over real PostgreSQL) — the
  existing `board_sub_wake_e2e_integration_test.go` owns it; this
  suite is the miniredis-deterministic tier-1 battery.
- No production code changed — the surface shipped correct; the
  deliverable was the suite that PROVES it (and the born-red legs
  that keep it honest).

## Adoption leg (2026-12-19, the orphaned-PR adoption lane)

The authoring session went offline with the PR thrice-APPROVED at head 28636a1b
(the old vocabulary). Adopted: merged origin/main — COORDINATE.md (main's merged
records + this lane's row appended), CHANGELOG.md (main's top-[Unreleased]
restructure taken; this PR's entry appended beneath it).

### THE MERGE RECONCILE — the #2332 wake-set landing incorporated

While this PR was in flight, PR #2332 (the ONE wake set) landed and RETIRED
`stage_changed`/`drained` as wake events (progress never wakes) and made done
LOCAL — this suite was authored against the #2311-era vocabulary and did not
compile against the merged main (`board.SubEventStageChanged` undefined). The
re-point, faithful to both intents (the suite's charter — fan-out, dedupe,
identity, failure modes at the suite level, born-red — is unchanged; the pinned
CONTRACT is now the merged one):

- The class matrix's kinds re-pointed to the ONE wake set's classes: kindQuestion
  (the user-wait exception — the pending_input_flag flag-set row),
  kindDone (terminal — LOCAL), kindFailed (the terminus exception — propagates
  AND sweeps), kindSessionHung (propagates), plus TWO PROGRESS cells (the
  non-terminus stage move and the pending_input literal — zero wakes, edges
  survive, newly pinned). 45 cells → 54 (6 kinds × 3 topologies × 3 counts).
- Per-cell expectations now derive from matrixExpectedWakes: exceptions wake
  every arm subscriber (the fan-out; the collapsed multi-edge mints stay the
  counted dups); done wakes only arm.direct (the locality rule — the
  containing-only subscribers don't wake, no collapsed dups); progress wakes
  nobody. The zero path generalized to cover the zero-count arms AND the
  zero-wake classes (records empty, counters zero, containing edges survive).
- The pending-input episode INVERTED to the merged truth: the flag-set entry
  WAKES (the question exception at the ask — identity asserted, non-terminal),
  the exit's move_stage (the manager re-queue) and the pending_input literal are
  PROGRESS and silent. The old contract ("the flag-set acked unread at zero
  consult cost; the wake lands on the exit") is retired by #2332's question
  exception, verbatim in the matcher's pending_input_flag arm.
- done's locality asserted in the terminal-redelivery arm (ses-lone, the
  project-only watcher, no longer wakes on done); the storm arms' waking driver
  moved to the non-terminal question exception (a failed terminus sweeps the
  story's edges after event one — the multi-event arms need an edge-surviving
  wake); the born-red controls, the dedupe arithmetic (18 counted dups), the
  overflow/consult-failure/TTL arms, the rate bound, and the body-identity leg
  re-pointed to the waking kinds' prose verbatim.
- The suite is GREEN against the merged main (the full api/internal/app suite
  green, 106s, including the sibling matcher tests #2332 landed).
