# Worklog: the B6 ssereconnect suite's verification + closure leg — the salvage pointer verified mis-deposited, the landed suite verified first-hand on the tip, the IC-3 stale-busy shape reproduced live, the nightly cadence cited

**Date:** 2026-12-25
**Session:** tsk-sacred-corridor-pricks (tsk-sacred-corridor-pricks's closure leg after three exhausted attempts): the deliverable — the B6 `HarnessSSEReconnectBusyTruth` suite — was already landed on origin/main by the REV-2 lineage; this leg verified every acceptance criterion FIRST-HAND on the current tip, verified-and-superseded the salvage pointer, and produced the records the lane never got (no worklog and no COORDINATE row rode the landing PRs for THIS task).
**Status:** Complete (verification + records; hand-off at PR open)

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
4. **Mocked per-PR variant; born-red: the 2026-12-14 stale-busy-after-reconnect shape reddens it** — MET. The fake world (real authority + real ABI surface + real client fold, only the harness process scripted) runs credential-free on every `-short` pass and the tier-1 battery; the incident shape is red at BOTH layers — the assertion layer (`TestBusyTruthPin_StaleBusyAfterReconnectGoesRed`) and the real process layer (the IC-3 stub-relay arm reproducing design-0050 phantom-busy against a SIGKILLed real v2.4.5 harness, captured first-hand here and on the nightly runner).

## The board mechanics record (honest ledger)

- On arrival the row was post-exhaustion (attempts=3, the 07:22:57Z failure verdict, cooldown to 07:26:37Z). At cooldown expiry the row reached the `failed` terminus; this session re-armed it (the documented re-pool: attempts reset to 0, fresh-judgment ledger) — the serve loop re-claimed it within 22 seconds (attempts=1 at 07:28:01Z).
- This session's charter claim token (`7c1683cb…`) was refused on every guard (`409 claim_token` on heartbeat/move: "requires a live claim (stage + token)") — the serve loop's claim carries its own token, and the row's assignee stamp churned through index names (`early-tanker-triumphs` → `stately-lavender-upholds`) while this session registered late as `vibrant-poncho-indicates`. Identity was verified first-hand, not assumed: `session_read` of `vibrant-poncho-indicates` returns this conversation's messages verbatim (e.g. message `938c1bc4` at 07:27:53.759Z, this session's own re-serve reasoning). The work proceeded regardless — the worktree/push/PR are charter-authorized writes; the in_review move is attempted with the charter token and the outcome recorded either way.
- No competing lane work exists: the only `sse`-named remote branch (`fix/sse-reconnect`) is PR **#25** (merged 2026-06-04, the epic-30 frontend reconnect — unrelated); no open PR touches this lane.

## CHANGELOG

None added — verification-only leg (no runtime code, no tests touched). The suite's own entry already shipped in **[0.44.53] - 2026-12-18** (the #2410 landing). Precedent: the tsk-open-moonlight-strolls closure leg (PR #2504) added no CHANGELOG entry either.

## Artifacts

- This worklog (`worklogs/NNNN_2026-12-25_sse-reconnect-busy-truth-verification.md`, NEW), `COORDINATE.md` (the task's row, NEW).
- Branch `test/harness-sse-reconnect-busy-state` (records commit), PR opened from it — the review lane owns the merge; never self-merge.

## Hand-off

PR open → review lane → APPROVED. The task moves to in_review with the PR as `evidenceUrl`; the AC evidence lives in this worklog + the nightly run 51572587158 + the runs recorded above.
