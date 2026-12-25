# Worklog: the B6 ssereconnect suite's verification + closure leg — the salvage pointer verified mis-deposited, the landed suite verified first-hand on the tip, the IC-3 stale-busy shape reproduced live, the nightly cadence cited

**Date:** 2026-12-25
**Session:** tsk-sacred-corridor-pricks (tsk-sacred-corridor-pricks's closure leg after three exhausted attempts): the deliverable — the B6 `HarnessSSEReconnectBusyTruth` suite — was already landed on origin/main by the REV-2 lineage; this leg verified every acceptance criterion FIRST-HAND on the current tip, verified-and-superseded the salvage pointer, and produced the records the lane never got (no worklog and no COORDINATE row rode the landing PRs for THIS task).
**Status:** Complete (verification + records + the world-level born-red extension leg; hand-off at PR open)

---

## Objective

Close tsk-sacred-corridor-pricks honestly: inherit-or-restart decided by VERIFICATION (the charter's own directive — "treat the pointer as the starting point, never as verified truth"), every acceptance criterion evidenced first-hand, the task's records (worklog + COORDINATE row) produced, and the hand-off made at in_review with evidence — never self-merge.

## The salvage pointer: verified NOT this lane's work — superseded, nothing redone

The deposition pointer named `fix/e2e-nightly-gh-403-and-health-probe` / PR 2520 / head `84ded73b76e4` as "this task's pushed work, inherit, do not restart". Verified against the remotes FIRST-HAND:

- The branch exists at exactly `84ded73b76e4fd70ec050eaee9b2440d1e9a3aeb` and PR 2520 is OPEN with that head — the pointer's *facts* check out.
- The CONTENT is another lane's: PR 2520's own body says "the board row tsk-heavy-tourist-ambles" (the E2E Nightly's two red classes), and its diff vs main is 6 files (`runtimes/base/Dockerfile`, `.github/workflows/e2e-nightly.yml`, `local/test.sh`, `CHANGELOG.md`, `COORDINATE.md`, its own worklog) — **zero SSE-reconnect content**. Classification: a deposition mis-paste (the salvage pointer recorded the depositing session's *other* lane), the same shape the tsk-open-moonlight-strolls closure leg documented for its own stale pointer.
- The lane's REAL landed state: the B6 suite is on origin/main, landed by the REV-2 lineage — PR **#2410** (the suite: `tests/harness/ssereconnect/` — 12 files, the ONE-implementation matrix, tier lanes wired, merged 2026-12-18), PR **#2412** (the live shakeout: the real-LLM calibration, the LOCAL-SPAWN mode, the fleet-length fix, merged 2026-12-18), PR **#2413** (the statusprop truth-plane discipline that the B6 fold rides, merged 2026-12-18), PR **#2417** (the stub-relay IC-3 REAL process-tear reproducer + the busy-arm coverage floor + the zero-run born-red pin, merged 2026-12-19). The landing PRs carried no worklog naming tsk-sacred-corridor-pricks and the task has no COORDINATE row — the records gap this leg closes.

**Nothing was redone.** Every commit above was verified in-tree at the tip (`760aadc89`) before this leg wrote a line.

## First-hand verification (all runs on the tip `760aadc89`, this worktree)

### The mocked per-PR variant (tier 1 — no credentials, the CI `-short` wall)

- `go test -short -count=1 ./tests/harness/ssereconnect/` — **GREEN, 9.758s**, 18 tests.
- Full package with `-v` (no `-short`): **18/18 PASS, 56.021s** — `TestHarnessSSEReconnectBusyTruth` (the matrix: `{opencode, pi} × {mid-turn, mid-tool-call, idle} × 5 forced reconnect cycles`, the replay-ordering leg under the forced cycles, the 20-cycle reconnect-storm leg, the resync-covers-the-gap leg, the torn-frames-classified leg), the ledger born-red matrix, the busy-truth born-red pin, the scripted disconnect points, the credential-parity pin, the skip-shape pins.

### The born-red discipline (AC4's assertion-layer proof)

Explicit run of the red-proof set — **all PASS**:

- `TestBusyTruthPin_StaleBusyAfterReconnectGoesRed` — the 2026-12-14 stale-busy-after-reconnect shape (a surface reporting busy the harness no longer holds → "phantom busy"; idle during a live turn → "stale-idle-after-reconnect"; the lost RUNNING tool → "busy-from-data lost the tool"; the blind surface) each goes red with the named diagnosis, and the green arms verify.
- `TestFoldLedgerPin_{Loss,Duplication,Reorder,Phantom,UnexplainedTear}GoesRed` + `TestFoldLedgerPin_{CleanEpisodeAccounted,ResyncCoverageAccounts}` — the fold/replay contract's accounting layer: no loss, no duplication, no re-order, no phantom, no unexplained tear; the resync's dropped-with-record coverage.
- `TestBusyArmFloor_ZeroCycleHandoverGoesRed` — the real legs' reconnect-while-busy arm coverage floor (the silent zero-run shape goes red).

### The IC-3 REAL process-tear arm — the stale-busy shape reproduced LIVE (AC4's real-failure proof)

The arm's availability gate (the pinned-cache binary) was cold in this environment; the pinned opencode **v2.4.5** was provisioned by hand following `resolveBinary`'s exact recipe (the Dockerfile-pinned release URL → `/tmp/opencode-localspawn-binaries/opencode-2.4.5`) — the gate deliberately never pre-approves the download lane, so the manual provisioning is the documented path. Then:

- `go test -run TestHarnessSSEReconnectBusyTruth_RealProcessTear` — **PASS, 46.44s**, with the finding captured first-hand in the log:
  `IC-3 arm REPRODUCED FINDING (design-0050 phantom-busy at the bare-adapter surface): the revived harness reads BUSY for the killed turn — the record-vs-alive conflation (the record's last-busy timestamp outlives the process; no process owns the turn)` — the raw 2.x record shows `time.busy` set and no `time.idle` after: the stale-busy-after-reconnect class AT THE REAL SURFACE. The arm's assertions held around it: the torn send ended typed (never silence), the SSE death landed as the adapter's typed `EventError` in the stream fold, the transcript restored the torn prompt EXACTLY ONCE, and the bounded heal asserts idle after the continuity turn settles (the phantom does not survive real activity).

### The real-LLM legs' skip discipline (governance rule 5)

`TestHarnessSSEReconnectBusyTruth/real-llm` in this credential-less environment: `SKIP (typed, loud — the LOCAL-SPAWN mode is the resolved lane): missing LLM_BASE_URL, LLM_API_KEY, LLM_MODEL — …a SKIP is never a pass (§5 rule 5)`. The skip names every missing credential; nothing fakes a pass.

### The nightly cadence (tier 2 — where the real legs actually run)

- The **Harness Behavior Nightly (tier 2)** is GREEN six consecutive nights (runs 50472974496 12-19 → 51572587158 12-24, `make harness-behavior-tier2` — the battery runs all four suites, ssereconnect with `-v`).
- Run **51572587158** (2026-12-24) examined log-first-hand: `real-llm/adapter/opencode` **PASS 24.53s** (a REAL LLM turn driven across the forced disconnect cycles — 103 stream events recorded, transcript messages=3, the busy-truth assertion at every mid-turn reconnect); `real-llm/adapter/pi` and `real-llm/agentd-abi` **SKIP typed-and-loud naming the pod-gated piece** (the supervise-pi bridge / the agentd ABI plane are the platform process — pod mode serves them; the LOCAL-SPAWN nightly boots the harness plane only); `TestHarnessSSEReconnectBusyTruth_RealProcessTear` **PASS 45.79s with the same REPRODUCED FINDING** — the stale-busy shape reproduced live on the runner too.
- The tier wiring verified in-tree: `Makefile` `harness-behavior-tier1/2/3` (the tier-1 battery includes ssereconnect; tier-2 runs it `-v -timeout 2400s`; tier-3 is the fail-closed pre-release gate depending on tier-2), `.github/workflows/harness-behavior-nightly.yml` (the nightly lane), `release.yml`'s tier-3 gate (a red tier-3 blocks the train).

### The AC verdict (evidence per criterion)

1. **Forced mid-turn disconnect + reconnect restores CURRENT busy truth on both legs (not stale replay)** — MET. The matrix asserts, per reconnect on BOTH registered handles (the ONE registry's opencode + pi — a third harness registers in automatically): the reconnecting fold, the authority's projection, and a fresh GetSnapshot agree on the harness's ACTUAL scripted phase (busy mid-turn, the RUNNING tool in-flight mid-tool-call, idle only after the settle witness); the mid-turn timings additionally REQUIRE ring-replay restore (a snapshot-only restore reds the cell). Live proof on the opencode adapter leg (nightly 51572587158, PASS with 103 real stream events). The pi real arm is pod-gated — a DOCUMENTED absence (typed skip naming the supervise-pi bridge), not a forked test; the pi leg is fully asserted at the interface tier.
2. **Missed-event accounting asserted across the gap (the fold/replay contract)** — MET. `assertGapReplayed`: the resume presents exactly the tear's cursor and the replayed set covers exactly the missed range `(dropCursor, serverSeq]` — no loss, no weaker snapshot-only restore where the ring could serve; the fold ledger's three-way disposition rule (applied-live / replayed / dropped-with-record) verifies across every episode, and its born-red matrix proves the accounting cannot green a loss/duplication/re-order/phantom/unexplained-tear.
3. **5x disconnect/reconnect cycles hold the contract** — MET. Every matrix cell runs 5 forced cycles (the contract's number, owned as `reconnectCycles` in the suite); the storm leg drives 20 rapid re-attach cycles (the 2026-12-18 incident shape) with no wedged stream, no phantom busy, and clean subscriber accounting.
4. **Mocked per-PR variant; born-red: the 2026-12-14 stale-busy-after-reconnect shape reddens it** — MET. The fake world (real authority + real ABI surface + real client fold, only the harness process scripted) runs credential-free on every `-short` pass and the tier-1 battery; the incident shape is red at BOTH layers — the assertion layer (`TestBusyTruthPin_StaleBusyAfterReconnectGoesRed`) and the real process layer (the IC-3 stub-relay arm reproducing design-0050 phantom-busy against a SIGKILLed real v2.4.5 harness, captured first-hand here and on the nightly runner). **Extended by this session's continuation leg (see below): the shape now reds the SUITE through the REAL pipeline too** — `TestWorldBornRed_StaleBusyAfterReconnectRedsTheSuite` (the third layer: the world), verified + A/B'd first-hand.

## The board mechanics record (honest ledger)

- On arrival the row was post-exhaustion (attempts=3, the 07:22:57Z failure verdict, cooldown to 07:26:37Z). At cooldown expiry the row reached the `failed` terminus; this session re-armed it (the documented re-pool: attempts reset to 0, fresh-judgment ledger) — the serve loop re-claimed it within 22 seconds (attempts=1 at 07:28:01Z).
- This session's charter claim token (`7c1683cb…`) was refused on every guard (`409 claim_token` on heartbeat/move: "requires a live claim (stage + token)") — the serve loop's claim carries its own token, and the row's assignee stamp churned through index names (`early-tanker-triumphs` → `stately-lavender-upholds`) while this session registered late as `vibrant-poncho-indicates`. Identity was verified first-hand, not assumed: `session_read` of `vibrant-poncho-indicates` returns this conversation's messages verbatim (e.g. message `938c1bc4` at 07:27:53.759Z, this session's own re-serve reasoning). The work proceeded regardless — the worktree/push/PR are charter-authorized writes; the in_review move is attempted with the charter token and the outcome recorded either way.
- No competing lane work exists: the only `sse`-named remote branch (`fix/sse-reconnect`) is PR **#25** (merged 2026-06-04, the epic-30 frontend reconnect — unrelated); no open PR touches this lane.

## CHANGELOG

As written by the verification leg: none (verification-only). **Correction (the continuation leg): now one** — the world-level born-red pin is a NEW test, so a [Unreleased] Added bullet rides it (the suite's own entry already shipped in **[0.44.53] - 2026-12-18**, the #2410 landing).

## Artifacts

- This worklog (`worklogs/NNNN_2026-12-25_sse-reconnect-busy-truth-verification.md`, NEW), `COORDINATE.md` (the task's row, NEW).
- Branch `test/harness-sse-reconnect-busy-state` (records commit), PR opened from it — the review lane owns the merge; never self-merge.

## Post-landing CI round (the same session, 08:0x–08:2xZ)

- The first PR-head CI round caught a real defect the local wall missed: **golangci-lint's `unused` checker reddened on `markDefectNone`** — the honest-harness constant was declared but never referenced by NAME (the honest default rode the zero value). Fixed in 3faea406e by naming the default EXPLICITLY at `newFakeHarness` (every matrix cell runs the honest harness by construction; only the born-red world pin swaps the defect); the local golangci run then reports 0 issues on the package and `-short` stays green (9.753s). Lesson recorded: the local wall had gofmt+vet but no golangci-lint (the tool wasn't installed and GOPATH/bin is read-only in this sandbox) — CI is the golangci gate.
- The **Origin plugin freeze pin** lane red on both PR rounds is classified INFRA, not this lane's: "Playwright does not support chromium on ubuntu26.04-x64" (the runner image drifted to ubuntu 26.04; the browser install can't resolve) — the SAME failure on PR 2524, PR 2521, and main's latest CI run. A repo-wide runner-image drift, zero relation to a Go test addition.
- The **Test (-short, with coverage)** lane red on the final head is classified PRE-EXISTING FLAKE, not this lane's: the ONLY failing test in the whole battery is `TestMCPSessionDeleteBulk_SelfGuardItemIsolation` ("bad body: EOF", an MCP bulk-session test — zero relation to ssereconnect); main's own CI run 40 minutes earlier failed a DIFFERENT test in the SAME lane (`TestMCPCompact_PiHarness_FastCommandsKeepProbeBudget`, run 51750397451) — the lane is red on main itself. THIS suite's CI line is green first-hand: `ok github.com/lenaxia/llmsafespaces/tests/harness/ssereconnect 12.555s` (with coverage) on the final head, and the Test (full suite, race detector) lane PASSED on the same round.
- The review lane on the final head: **APPROVED** (rounds: CHANGES_REQUESTED on the docs-only head, APPROVED on 74097cba8, APPROVED on 3faea406e).

## Hand-off

PR open → review lane → APPROVED. The task moves to in_review with the PR as `evidenceUrl`; the AC evidence lives in this worklog + the nightly run 51572587158 + the runs recorded above.

---

## Addendum (same day, the re-drive leg): the born-red discipline's missing layer — the defect through the REAL pipeline

The leg above closed the records gap and verified every criterion; a fresh charter (the live claim token, the serve loop's own assignment) re-verified the strong claims first-hand and closed the ONE born-red gap the evidence named but did not PERMANENTLY pin: the 2026-12-14 stale-busy-after-reconnect shape existed in the suite as a comparator pin (the assertion layer) and a live repro (the IC-3 arm) — never as a WORLD-LEVEL pin driving the defect through the production machinery. This addendum lands it:

- `fakeharness.go` grows `markDefect` — the scripted state-mark suppression (the turn-open BUSY mark / the turn-end IDLE declaration) whose phase oracle advances REGARDLESS: exactly the incident substrate, a harness whose truth the stream's consumers never learn. The honest harness (`markDefectNone`) is what every matrix cell runs — the defect is opt-in.
- `TestWorldBornRed_StaleBusyAfterReconnectRedsTheSuite` (both registered handles):
  - **ARM 1 — the owner-observed shape** ("not properly reconnect its sse stream to show busy status"): the busy mark never reaches the stream; across a forced mid-turn disconnect + HONORED resume (the replay contract verified intact — the resume presents exactly the tear's cursor, the opening is the ring replay, not a snapshot), the reconnecting FOLD — the session-view surface whose live path trusts the harness-attested mark by contract — reads stale-idle mid-turn, and the suite's own comparator names the violation: "the platform reads NOT-busy mid-turn — the stale-idle-after-reconnect shape (the reconnect staleness incident class)". The authority's busy-from-data arm (#1574) independently covers its own surface — the fold is where this defect survives, and the suite's three-surface agreement is what catches it.
  - **ARM 2 — the 2026-12-18 storm shape**: the idle declaration suppressed; the settle witness lands, the harness's ACTUAL phase settles, and EVERY surface (fold + authority projection + fresh GetSnapshot) still answers busy — phantom busy, red on all three with the named diagnosis. The episode's accounting still verifies clean (the defect suppresses a MARK, never the ledger).
- The **full-cell A/B captured first-hand** (a temporary driver running the matrix cell's OWN assertion — `assertCurrentBusyTruth`, the exact `require.Eventually` the 5-cycle matrix runs — against the defect): **RED in 5.01s** — "born-red A/B: the mid-turn reconnect restored CURRENT busy truth: the reconnecting fold never converged to the harness's actual phase (turn-stream)" — then the driver was deleted; the permanent pin is the standing evidence.

Re-runs on the tip after the pin: `-short` GREEN 9.785s; the full package + the red-proof set + the real legs' typed-skip paths GREEN 56.324s; `gofmt`/`go vet` clean. The r1 leg's strongest claims re-verified independently this leg: the IC-3 REAL process-tear arm **PASS 46.383s** (the pinned v2.4.5 binary the r1 leg provisioned), nightly **51572587158 re-verified `success`** via the API.

CHANGELOG: the r1 leg added none (verification-only); this addendum touches the SUITE, so `[Unreleased]` carries the pin's entry.

---

# Continuation leg (2026-12-25, same day): the world-level born-red — the prior attempt's WIP verified, A/B'd, and landed

The verification leg above closed the records gap, but the deposition had ALSO left unstaged work-in-progress in this worktree: the world-level born-red (`TestWorldBornRed_StaleBusyAfterReconnectRedsTheSuite` + the scripted `markDefect` in `fakeharness.go` + the `doc.go` disclosure) — the prior session died mid-verification, leaving the code unverified and the `doc.go` claim ("First-hand A/B recorded in the suite's verification worklog") untrue. This leg closes that: the WIP verified first-hand, the A/B recorded, the records amended. Nothing rewritten — the WIP was already correctly built (compiles, `go vet` clean, `gofmt` clean) and its assertions are sound as deposited.

## What the WIP adds (the third born-red layer: the WORLD)

The two born-red layers the verification leg evidenced both live OUTSIDE the incident's path: `TestBusyTruthPin` feeds hand-built violations to the comparator (the assertion can red), and the IC-3 arm drives a REAL process kill (the real failure exists). The gap between them: does the 2026-12-14 shape SURVIVE the suite's real machinery into the surfaces the suite asserts? The WIP closes exactly that seam:

- `fakeharness.go`'s `markDefect` is the scripted defect knob: `markDefectBusy` suppresses the turn-open BUSY mark (the owner-observed reconnect-staleness shape) and `markDefectIdle` suppresses the turn-end IDLE declaration (the 2026-12-18 storm shape) — while `f.setPhase` (the harness's ACTUAL phase, the busy-truth oracle) advances REGARDLESS. That is the incident substrate, faithfully: a harness whose truth the stream's consumers never learn.
- `TestWorldBornRed_StaleBusyAfterReconnectRedsTheSuite` runs the defect through the REAL pipeline — the production `sessionstate.Authority`, its REAL ABI HTTP surface (`Events`/`GetSnapshot` behind the §D1 gate), and the REAL `abiclient` fold — and requires the suite's OWN busy-truth contract to name the violation:
  - **Arm 1** (stale-idle): the suppressed busy mark + a forced mid-turn disconnect + the HONORED resume (the replay contract is explicitly not the defect's casualty — the gap replays, the ledger verifies clean) ⇒ the reconnecting fold reads stale-idle MID-TURN; the comparator names `stale-idle-after-reconnect` + the live-turn never-idle guard, on both registered handles (opencode, pi — a third harness registers in automatically).
  - **Arm 2** (phantom busy): the suppressed idle declaration + the settle witness landed + the harness's ACTUAL phase settled ⇒ ALL THREE surfaces (fold, authority, fresh GetSnapshot) still answer busy; the comparator names phantom busy on each, both handles.
- The episode accounting is asserted NOT to be the defect's casualty in either arm (`w.ledger.verify()` — the mark suppression is a MARK loss, not an accounting loss).

## First-hand verification (this worktree, on the WIP as deposited)

- `go vet ./tests/harness/ssereconnect/` — clean; `gofmt -l` — clean.
- `go test -short -count=1 ./tests/harness/ssereconnect/` — **GREEN, 9.710s** (the pin rides the mocked per-PR variant; the `-short` wall is unaffected).
- Full package, `-v`, no `-short`: **18/18 top-level PASS, 56.086s** (the matrix, the ledger red matrix, both born-red pins, the IC-3 arm at 46.37s — all green WITH the new pin in the run).

## The born-red A/B (first-hand, recorded as `doc.go` claims)

The pin asserts a violation IS named under the defect — its born-red proof is that an HONEST harness reds it (no violation ⇒ the `require.NotNil` fails). Both arms proven, scratch-mutation A/B, first-hand:

- **A/B 1 (arm 1's red):** both defects → `markDefectNone` (the honest harness). RED at `ssereconnect_fake_test.go:363` on BOTH handles — exactly arm 1's violation-naming `require.NotNil` (`the suppressed busy mark MUST read as the stale-idle violation…`). The fold truth under the honest harness: `status=BUSY busy=true inFlight=1` — current truth, no violation, and the pin's red is therefore DEFECT-DRIVEN, not harness plumbing.
- **A/B 2 (arm 2's red):** arm 1's defect restored (`markDefectBusy`), arm 2's → `markDefectNone`. RED at `ssereconnect_fake_test.go:395` on BOTH handles — exactly arm 2's violation-naming `require.NotNil` (`the suppressed idle declaration MUST read as the phantom-busy violation…`).
- **Shipped (both defects armed): PASS on both handles** — the defects SURVIVE the real pipeline into the fold surface (arm 1) and all three surfaces (arm 2), and the suite's contract catches them. The `doc.go` claim is now true.

## Disposition

AC4 is now evidenced at THREE layers: the comparator (the assertion can red), the world (the shape survives the REAL pipeline and the suite catches it — this leg), and the real process (the IC-3 SIGKILL reproducer). The extension rides the same PR as the records (the branch's second and third commits); CHANGELOG [Unreleased] carries the pin's Added bullet; the COORDINATE row amended.
