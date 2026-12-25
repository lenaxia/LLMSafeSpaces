# 1487 — the pending_input lifecycle suite (tsk-crimson-barn-sings)

**Date:** 2026-12-25
**Task:** tsk-crimson-barn-sings — the question/callback lifecycle suite (the 2026-12-16
owner directive "what about questions/callbacks?": the pending_input flow is the
platform's question/callback mechanism — and its lifecycle was UNTESTED at the
behavioral level).
**Branch:** `test/question-callback-lifecycle` (off origin/main)
**PR:** opened on push — `test(harness): the pending_input lifecycle suite — the
question/answer/resume legs, the wait-freeze, the slot/lease interaction — the class
matrix × both harness legs, born-red (tsk-crimson-barn-sings)`

## 0. The salvage-pointer verification (the charter's handoff discipline)

The deposition pointer named branch `test/send-settle-totality` / PR #2403 / head
`a6c5b7a2f1da`. VERIFIED FIRST-HAND (fetch + gh pr view + the branch's full commit
log): PR #2403 is the **B1 send/settle totality suite of task
`tsk-modest-wolfhound-indicates`** — merged 2026-12-17T23:25:33Z — and every commit
on that branch (43ff1d63…28bfe3ab, ten salvage legs) is send-settle worklog
bookkeeping. NOTHING on the pointer branch is question/callback work; there was no
`test/question-callback-lifecycle` branch on origin; the COORDINATE.md grep for
`crimson-barn` matched nothing. **The pointer is mis-addressed to this lane —
verified, not assumed; the lane started clean from origin/main** (b8544d7f, past
0.44.74). What the pointer DID give the lane: the sendsettle suite as the worked
template (the ONE-implementation shape, the leg handle, the tag-off loud skip, the
tier-1 wiring), inherited per the charter's "ONE suite, harness-parameterized"
requirement.

## 1. The documented machinery (read first-hand, every site)

The suite pins the DOCUMENTED behavior — read at every owning site before writing
a single assertion:

- `pkg/board/wait.go` — board_wait (DeclareWait, migration 000060): the worker
  surface's typed-wait entry; waitOn='user' is the flag-op byte-identical
  (pending_input + pending_origin='worker' + wait_on='user' + wait_reason, the
  per-episode raise epoch 000069); waitOn='event' stays UNflagged with the closed
  condition grammar (pr_merged/ci_green/story_done); the refusal classes (stage
  from-in_progress-only — **the wedge class**; the live-claim-token in-flight
  guard; the #2203 reserved-prefix guard — the composer's namespace is
  unforgeable; the 512-byte cap; the placeholder class; one active event-wait per
  story; the two conversion directions, each audited wait_cleared).
- `pkg/board/stage.go` — the stage machine: pending_input is a FLAG riding the
  real stage (in_progress), enterable from in_progress/in_review; the exits are
  the manager-surface-only human writes; the SETTER'S RETRACTION
  (tsk-smooth-myriad-remembers): the worker-set flag's in-place clear — claim,
  lease, identity, attempts untouched, no mint, no transition row, the suspended
  clock resumes (re-armed, never consumed); the manager exits: →in_progress (the
  resume re-claim — fresh token+lease, attempts=0 the ONE attempts reset, the
  spawn nudge with the interrupt arm) and →backlog (the re-queue, attempts=0, no
  nudge); the read edge composes pendingInputExit on every flagged row and EVERY
  frozen-route refusal names the clear paths.
- `pkg/board/reconciler.go` — the pendingCoupling (#2127): the AUTOMATIC
  user-wait — the harness ask registry's unanswered asks stage the row
  (worker-origin, the composed reason naming the ask class, the counts riding the
  pending_stage event), the resolution resumes IN PLACE (flag cleared, the lease
  re-armed, token unchanged — no mint); the r1 class-transition refresh (a
  resolved ask must not leave the board naming the wrong class); the #2203 prefix
  discriminator (the coupling clears only its OWN parks — a DECLARED wait holds);
  the F2 ask-loop escalation terminus (0073 §3.3).
- `pkg/board/phantom_reap.go` + `pkg/board/slot_gate*` — the parked row's slot
  RELEASE (the gate's `AND NOT t.pending_input`) and the ladder exclusion (the
  victims scan, the quiet-wake candidates) — the 2026-12-14 lease-wedge finding's
  structural counter-arms.
- `pkg/board/subscriptions.go` — the question wake vocabulary: "failures and
  questions wake you wherever they happen" — SubEventQuestion is the exception
  class; the wake mint rides the event plane the publisher seam carries.
- `api/internal/app/board_pending_input.go` — the production PendingInputSource
  (#2127 wiring): the harness's live ask registry through the adapter ListPending,
  the #1959c phrase→raw identity discipline, the failure posture (unknown never
  masks as authoritative empty).

## 2. The suite — ONE implementation, harness-parameterized, zero per-leg bodies

`tests/harness/questioncallback/suite_test.go` (`//go:build integration`), the
sendsettle construction discipline:

- **The harness legs** — `harnessLeg{name, askSurface, newRegistry}` over the
  abstract `askRegistry` interface (the session contract's InputRequest
  vocabulary — the harness-agnostic ask shape). The legs differ ONLY in their
  declared pending-ask capability (the §1.3 flag discipline):
  - **opencode** (`askSurface: true`): the REAL `opencode.Adapter` over the
    adapter package's scripted harness, extended with the scripted ask registry
    (`ArmPendingAsks` — the V1 `/question` + `/permission` lists the production
    consult polls; unarmed = the documented 404 authoritative empty, armed-and-
    cleared = the ask RESOLVED). The REAL parse path produces every ask.
  - **pi** (`askSurface: false`): the REAL `pi.Adapter` — ListPending is the
    AUTHORITATIVE EMPTY (pkg/agent/pi/adapter.go's §1.5 no-ask-surface contract).
    The declared-path cells run the universal contract; the registry-path cells
    SKIP TYPED NAMING THE FLAG (`harness.ask_registry` documented absent — §5
    rule 5), never silently untested.
- **The world** — the REAL `board.Service` + the REAL `Reconciler` over real
  PostgreSQL (the PG board lane: the invariants under test ARE Postgres
  arbitration), the pending source being the PRODUCTION
  `board.NewAdapterPendingInputSource` (moved from api/internal/app as the
  exported constructor — the app composes the same source through a delegating
  wrapper; zero production behavior change), the seams scripted at their
  production interfaces: the spawner (the wake witness — a fresh worker receiving
  the token in its charter), the aborter (the wake's interrupt arm), the worker
  messenger (the directive plane), the event publisher (the §4.6
  persist-then-publish plane), and the reconciler's sweep (the coupling's
  auto-stage / auto-resume arms). Wake assertions read the DELTA against the
  claim-time baselines (the claim is itself a mint arm).
- **The class matrix** (45 cells; the totality ledger fails the run on any missing
  cell or any undocumented skip):
  - question type: block-on-answer (the declared board_wait), fire-and-forget
    (the registry ask — the worker never declared, the platform stages),
    multi-question (re-asks under the raise epoch; permission+question counts
    composing; the foreign-session filter);
  - answer timing: immediate (the manager re-claim wake / the setter retraction /
    the coupling's resolution resume), delayed (the wait HOLDS across sweeps; the
    class-transition refresh — a partial resolution is NOT a resume), never (the
    wait holds to the human's exits; the frozen-state refusals name the paths);
  - the wait-refusal battery (11 documented classes) and the event-wait
    lifecycle (declare-and-sit UNflagged — the ladder does NOT freeze an
    event-wait; the two conversions, each audited);
  - the slot/lease interaction: the parked row RELEASES its slot (the next story
    claims through the one-slot gate — the pool never starves behind a question)
    and its lease clock is SUSPENDED across sweeps (never consumed, never
    re-armed behind its back) — the 2026-12-14 lease-wedge class's counter-arms.
- **The legs are handles, not bodies**: every cell body is written ONCE and runs
  over both legs — zero per-leg test bodies (the ONE-implementation rule).

## 3. The verification (first-hand, this sandbox)

- Environment: no PG server ships in the sandbox (psql client only — the recorded
  sandbox class) — a standalone PostgreSQL 16.4 fetched to /tmp
  (theseus-rs/postgresql-binaries), initdb'd, the repo's 69 migrations applied in
  order via psql; the lane's DSN exported as TEST_DATABASE_URL. The existing
  `TestBoardSuite/TestSlotGate_PendingInputReleasesSlotAndReclaimsThroughTheGate`
  smoke-ran green FIRST (the environment validated before building on it).
- **The suite: 45 cells — 41 PASS + 4 typed skips** (the pi registry cells, each
  naming `harness.ask_registry` documented absent), the totality ledger green,
  `go test -tags integration ./tests/harness/questioncallback/` ok (7.7s).
- The touched packages' families green on the restored tree:
  `go test -tags integration ./pkg/board/` FULL package ok (157.7s — every
  existing board family over the moved composition + the extended scripted
  harness), `./api/internal/app/` (TestBoardPending|TestPin_2118) ok,
  `./pkg/agent/opencode/` (TestScriptedHarness|TestAdapter_ListPending) ok.
- gofmt clean, `go vet` clean (unit + integration tags, all touched packages),
  `go run ./cmd/repolint` — ALL CHECKS PASSED (incl. the harness-behavior-coverage
  gate: no enumerated item entered or left either inventory, no manifest row
  touched — the suite is a NEW lane, not a contract re-enumeration).

## 4. The born-red A/B (the #2416 discipline — mutations scratch-only, never committed)

Four mutations, each applied to the worktree, run against the affected cells, then
REVERTED (the diff after the A/B carries none of them — verified):

| Mutation | The class | The red set (first-hand) |
|---|---|---|
| **M1** — the question's plane publication muted (wait.go's flagEvt append dropped) | the invisibility class (the wake's silent hole: a question that COMMITS but never PUBLISHES) | `opencode/declared/immediate_answer_manager_reclaim_wakes` ("the question reached the event plane") + `immediate_answer_retraction_preserves` (the precondition) — exactly the plane-publication cells |
| **M2** — the #2203 prefix guard dropped (the coupling's resume arm clears ANY worker-origin park) | the silent-drop class (the declared wait destroyed on the first sweep — the soak's exact M2 false-wedge shape) | `opencode/declared/delayed_answer_wait_holds` + `opencode/registry/immediate_answer_auto_resume` (both: "the declared wait is not the coupling's to clear") |
| **M3** — retractionEligible neutered (the setter's resume path gone) | the context-loss class (the preserve-case gone; the setter frozen) | `opencode/declared/immediate_answer_retraction_preserves` — the preserve-case cell alone |
| **M4** — the exit's spawn nudge muted (exitPendingReclaim's spawn=false) | the wake class (the answer no longer wakes a fresh worker) | `opencode/declared/immediate_answer_manager_reclaim_wakes` ("the answer wakes: ONE fresh worker spawned") — the wake assertion alone |

Every mutation reddens EXACTLY its class's cells and nothing else — the detection
property. Restored → 45/45 green.

## 5. The observed edges (recorded, not asserted as contract)

- The wait lifecycle's declaration/conversion events (`wait_declared`,
  `wait_cleared`) and the pending exits' `pending_input_flag` (flagclear /
  flagretract) COMMIT to the board_events trail but do not ride the SSE event
  plane — only the QUESTION's raise publishes (the documented wake surface: "a
  question must REACH the event plane to wake the story's subscribers"). The
  suite asserts the plane for the raise and the trail for the rest, per the
  documented surfaces. The asymmetry (a retraction's subscribers hear nothing) is
  recorded here as an observed edge, not a defect claim — the subscriber wake set
  (SubEventQuestion = the raise) is the documented vocabulary.
- The retraction's `move_stage` audit echo rides board_events (the verb's write)
  while NO board_transitions row lands (the real stage never moved) — the suite
  pins the transitions LEDGER, not the verb echo.

## 6. The wiring

- `Makefile` — the tier-1 battery gains the suite leg (after sendsettle; typed
  skip on absent TEST_DATABASE_URL — the battery runs PG-less in the Test job and
  the suite runs green on the PG lane).
- `.github/workflows/ci.yml` — the board-generation-suite (PG) job gains the
  suite as its own `-v` step (the r1 rule's own evidence: every family in the
  output).
- `tests/harness/README.md` — the suite table row.
- `pkg/board/pending_input_source.go` (NEW) — the production composition exported
  (`NewAdapterPendingInputSource` + `PhraseLookup`), moved verbatim from
  api/internal/app; `api/internal/app/board_pending_input.go` — the delegating
  wrapper (the app wiring byte-identical, the compile-level pin intact);
  `pkg/agent/opencode/scriptedharness.go` — the scripted ask registry
  (`ArmPendingAsks` + the two list routes: unarmed 404, armed-and-cleared empty).
- `CHANGELOG.md` [Unreleased] Added; this worklog; the COORDINATE.md row.

## 7. Honest scope notes

- The suite pins the BOARD-level lifecycle (the question surfaces, the wake
  machinery, the wait semantics, the slot/lease interaction) at the abstract
  interface the harness handle parameterizes. The FRONTEND question render (the
  structured card) is §2.10's RC-2/RC-3 — component/e2e layers ABOVE the harness
  ceiling, pinned by the #2469 family; the suite does not re-assert them.
- The ask-loop escalation terminus (0073 §3.3 F2) is pinned by pkg/board's own
  coupling family (the askEpisodeBudget seam); the suite's "never" registry cell
  asserts the hold shape (the unresolved ask never auto-resumes, the row never
  wedges) without re-pinning the terminus.
- The wait-event-broker (the event-wait's RESOLUTION machinery) is the broker
  story's lane (the wait_declared events minted here are its input; the suite
  pins the declaration's commit + the grammar, not the broker's fire).
