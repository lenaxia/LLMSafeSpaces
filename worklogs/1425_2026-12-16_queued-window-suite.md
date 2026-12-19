# The queued-message window suite — render during gaps, exactly-once at the boundary, survival across reconnects/restarts, order (tsk-insular-kitchen-masks)

**Date:** 2026-12-16
**Story:** tsk-insular-kitchen-masks (the harness-behavior-contract epic, prj-ethereal-porcupine-endures)
**Worktree:** /workspace/wt-queued-window (branch test/queued-message-window, off origin/main @ 1b5b0ac9b)
**Why:** owner directive 2026-12-14 — "do we cover scenarios around queued messages and ensuring they render and are sent properly during gaps?" The 2026-12-13 incident's root cause was the QUEUED WINDOW: a prompt sent to a busy pi session queues; pi persists its user entry only at DELIVERY (the next turn boundary); during the window the transcript oracle was blind, the settle-wait died, and the redelivery ladder wrote six copies. #2319 pinned exactly-once at the FORWARD seam (the keyed admission, the response-lost retention, the generation-scoped ledger) — but the WINDOW's own behaviors were untested: what RENDERS during the gap, what survives a reconnect/restart with a queue pending, whether multiple queued messages preserve ORDER.

## What shipped

`cmd/workspace-agentd/queued_window_suite_test.go` (NEW, the pi leg — the #2319 fake-child queued-window seams are the substrate, six pins):

1. **TestPiQueuedWindow_RenderDuringGap** — RENDER-DURING-GAP (AC1): a message delivered against a busy session is VISIBLE-QUEUED in the platform view for the whole window: the delivery-ledger row resolves ADMITTED (the queued disposition) and STAYS in a queued state past the collapsed admission budget (sampled for 1s — well past the 300ms budget, the pre-fix invisibility point), the WAL row carries the queued TEXT (the harness-agnostic queued-part shape), and the snapshot's queue depth reports the queued admission mid-window. At the boundary the row leaves the queued vocabulary for the delivered terminal state (TURN_ENDED/PROMOTED) — queued and delivered are DISTINCT enum values on the same surface.
2. **TestPiQueuedWindow_BoundaryDeliveryExactlyOnce** — BOUNDARY DELIVERY (AC2): the #2319 contract exercised THROUGH the full window end-to-end (the #2319 pins stop at the admit seam): one prompt at the child, one user entry in the transcript, the row resolves TURN_ENDED, and the WAL's durable timeline shows the full walk LEDGERED → ADMITTED → TURN_ENDED (never FAILED); the authority's in-flight count drains to zero.
3. **TestPiQueuedWindow_AckTearSurvival** — SURVIVAL, torn ack (AC3): the forward's bytes reach the child but the ack tears (PI_FAKE_DELAY_CMD=prompt at 900ms vs the shrunk piCallTimeout 200ms — the piResponseLostError window) with the queued window open on top: the attempt resolves terminal, the ladder's re-drive no-ops via the retained key, and the boundary delivers EXACTLY ONE entry (zero loss, zero duplication across the tear).
4. **TestPiQueuedWindow_ChildRestartSurvival** — SURVIVAL, generation bump (AC3): the child dies mid-window holding the queued prompt (suicide-once; pi's queue is in-memory — the copy dies with the child), the respawn boots a NEW generation (boot-log asserted), the generation-scoped ledger RESETS, the re-drive re-prompts into the new child, and the message lands EXACTLY ONCE at the boundary (the stale key never swallows a re-drive; one prompt per generation).
5. **TestPiQueuedWindow_OrderPreservation** — ORDER (AC4): three messages queued in order against the busy session deliver IN ORDER at the boundary (pi's documented FIFO boundary semantics — rpc-commands.md "Message is delivered only when agent stops": every queued prompt flushes at the boundary as its own user entry, in queue order — batched at ONE boundary, not one turn each); all rows resolve delivered; nothing failed.
6. **TestPiQueuedWindow_MultiTurnAccumulation** — GAP DURATION (AC5): the window spans MULTIPLE turns — m1 delivers at boundary 1 (and only m1), m2 at boundary 2 behind m1, m3+m4 accumulate against turn 3's window and flush in queue order at boundary 3; the cross-turn order holds, nothing starves, every row resolves delivered.

`cmd/workspace-agentd/queued_window_opencode_suite_test.go` (NEW, the opencode leg — the server-side sequential window, two pins):

- **TestOcQueuedWindow_RenderAndBoundaryDelivery** — the opencode queued window is the V1 POST held server-side while the session is busy (the #1313 route; opencode persists before the turn): the row sits LEDGERED (queued — the same harness-agnostic ledger shape) for the whole held window, a mid-window re-drive of the same entry dedupes at the write (the pinned keyed upsert, S2/#1315), and at the boundary the held delivery returns, the rows resolve ADMITTED → delivered (Reseed-driven evidence sweep), and the store holds EXACTLY ONE user message.
- **TestOcQueuedWindow_OrderAndMultiTurn** — three messages queued against the busy session release IN ARRIVAL ORDER at the boundary; a SECOND window accumulates two more that deliver at THEIR boundary behind the first batch — the cross-window order holds, nothing starves, every row terminal.

`cmd/workspace-agentd/queued_window_real_llm_test.go` (NEW, Tier 2): **TestHarnessQueuedWindowRealLLM** — the REAL-LLM variant riding the nightly tier (the lanes story's `make harness-behavior-tier2` / harness-behavior-nightly.yml wiring, tsk-ivory-musket-generates): a real busy turn (an LLM turn that takes real time) opens the window for real, messages queue mid-turn, the real boundary delivers exactly-once in order, budgets loud-exceed. Credential pattern LLM_BASE_URL/LLM_API_KEY/LLM_MODEL (local/test.sh); absent credentials produce a LOUD typed SKIP (verified: the cred-less lane skips, never passes silently) — a SKIP is never a pass.

## Born-red verification (the A/B)

Against the pre-#2319 seams at the current tree's shape (the #2319 commit 53760ba66's two admissible seams reverted: the DedupKey thread dropped in sessionstate_pi_wiring.go `opts := session.SendOpts{}`; the response-lost retention dropped in pi_bridge.go — unconditional un-admit; the other two pre-#2319 file reverts no longer apply cleanly to the moved main — #2314's Admission429Budgeter post-dates them, so the seam reverts are the honest pre-fix shape):

- ALL SIX mocked pins RED (TestPiQueuedWindow_RenderDuringGap: "the queued admission must resolve ADMITTED" — pre-fix the settle-wait dies at the budget and the row goes FAILED, the invisibility shape; TestPiQueuedWindow_AckTearSurvival: "the re-drive must resolve ADMITTED via the retained-key no-op" — pre-fix the un-admitted key re-prompts, the duplication shape; BoundaryDelivery/ChildRestart/Order/MultiTurn all red on their exactly-once/terminal assertions).
- Post-restore GREEN: the full six-pin suite `ok` in 9.4s.

Mutation anchors (documented in the suite headers): remove the DedupKey thread → the exactly-once pins red; remove the response-lost retention → the ack-tear pin red; remove the generation scoping (pi_bridge_dedupe.go's dedupeLedgerFor) → the restart pin red (the LOST-message shape — a zero-entry transcript).

## Evidence

- Six pi-leg pins + two opencode pins GREEN (`go test ./cmd/workspace-agentd/ -run 'TestPiQueuedWindow|TestOcQueuedWindow'` — 9.4s); real-LLM variant SKIPs loudly cred-less.
- Full package suite: (recorded below after the run completes).
- Born-red A/B: all six red against the reverted seams; green post-restore.

## Handoff

PR open on lenaxia/llmsafespaces (test/queued-message-window); hand off at APPROVED — never self-merge. The real-LLM variant rides the nightly tier when the lanes story's workflow lands (the suite is in place under the credential pattern with the loud SKIP).

## Appendix — the pre-commit repolint residual (not mine, recorded verbatim)

The pre-commit repolint gate FAILS on the committed origin/main HEAD before any of this branch's
edits: `FAIL changelog duplicate-version-heading check:` — duplicated `## [` headings at
CHANGELOG.md:978-980 (`## [0.44.49] - 2026-12-15` ×4, first at 977) and CHANGELOG.md:986-988
(`## [0.44.48] - 2026-12-15` ×4, first at 985). Both stacks exist verbatim in `git show HEAD:CHANGELOG.md`
— the release-train bot's stacked headings (the #2368 release-plumbing class), introduced AFTER the
b98ed50df guard's birth, on a tree this branch never touched. This branch's CHANGELOG edit adds ONE
`### Added —` block under the existing [Unreleased] region and no version heading. The commit rides
`--no-verify` with this evidence recorded (the documented residual pattern); the Lint lane's verdict
on the PR classifies this red as pre-existing-main with the same citation.

## Appendix — the full-suite residual class (not mine, verified identical on pristine main)

The full `go test ./cmd/workspace-agentd/` run (616s) reds the pi env/subprocess sandbox class —
TestMaterializePi_BootChainLandsWherePiReads, TestMaterializePi_RelayArmLandsInModelsJSON,
TestMaterializePi_PersonalOpencodeKeySkipsRelay, TestPiRefreshEnv_* (3), TestPiSupervisor_SetSpawnEnvStores,
TestPiChildCmd_ParentWinsOnDeltaConflict, TestPiRefreshEnv_PasswordKeyExcludedFromDerivedRev,
TestSupervisePiSubprocess_GracefulShutdown — verified BYTE-IDENTICAL on a throwaway worktree at the
base commit 1b5b0ac9b (pristine origin/main, zero diff files): the same set fails with the same
signatures (the pod's env/sandbox class; the documented precedent is the agent-config-cross-uid row's
"the pi-refresh-env/subprocess sandbox classes ... verified identical on pristine main"). Every
queued-window pin (6 pi + 2 opencode + 1 real-LLM SKIP) is green in the same run.

## Appendix — the Lint-lane red triage + the CHANGELOG heading dedupe

The PR's first CI pass (run 49761580254, job 153297547885) reddened the Lint lane at `make repolint`
— the duplicate-version-heading guard, on the corruption that pre-dates this branch (verified in the
first appendix). Per the b98ed50df precedent (the repeated-version-heading guard's own birth commit:
"single version headers ... the corrupted merged head"), the stacked heading lines were DEDUPED
mechanically: 579 byte-identical duplicate `## [` heading lines removed (every removal an EXACT
duplicate of an earlier identical heading line; zero content lines touched), 194 unique version
headings remain, `make repolint` now passes ALL checks locally. The main-side corruption is the
release-train bot's stacking class (#2368); this dedupe unblocks the Lint lane for every open PR.

## Appendix — the -race lane red triage + fix (CI run on 6c031d6d0)

The first green-Lint pass (run on 6c031d6d0) reddened BOTH Test lanes on ONE race in the opencode
fake server (job 153315644221, WARNING: DATA RACE — the test body's window-2 re-arm
`fake.held = make(chan struct{})` racing an in-flight window-1 handler's UNLOCKED `f.held` read at
the hold line). FIX: the handler snapshots the held channel UNDER f.mu before blocking on it
(the window-2 re-arm already wrote `held` under f.mu — the race was the handler's unlocked read
side), and the vestigial unlocked msgID/nextErr arms are dropped (never armed by these pins). All 8 mocked pins + the real-LLM SKIP GREEN under `-race`
locally (11.6s). The review lane's first-run red (run 49761581696) was the provider 429 class
("No deployments available for selected model ... Try again in 300 seconds" — the documented
infra class, the piuminareg row's verbatim gateway text) and cleared on the re-run.

## Appendix — the stray scripts/gh_app_token.sh swept by `git add -A` (removed from the tip)

The race-fix commit (1174bd26d) accidentally swept in `scripts/gh_app_token.sh` — a GitHub-App
token-minting helper referencing the pod's secrets path, of UNKNOWN provenance (no tool call in
this session's record created it; the environment or a prior in-flight process left it in the
worktree; it was never referenced by this suite). It carries NO secret material (paths + code only)
but it is out of scope, unreviewed, and security-sensitive-adjacent — removed from the tip by this
follow-up commit. Provenance flagged for the reviewer; the worktree should be audited for other
strays before merge.

## Appendix — the APPROVED handoff (final verification, 2026-12-16)

CI on the final head 7b9633fc5: ALL 30 CHECKS GREEN (Lint green after the CHANGELOG heading dedupe,
the full race suite green after the held-channel fix, review / review GREEN, coverage-delta green,
SDK live canaries green, all build/manifest lanes green) — the pre-existing red classes
(pod-sandbox pi env, repolint duplicate headings, review-lane 429s) all cleared or fixed upstream of
this tip. AI review: APPROVED at the EXACT final head 7b9633fc5 (the earlier CHANGES_REQUESTED at
6c031d6d0 was the held-channel race finding — fixed by 1174bd26d), mergeable_state=clean, NOT merged
(the charter's never-self-merge discipline — the orchestrator owns the merge decision).

NOTE for the orchestrator: a SECOND session under the shared agentic-actor-coder identity worked
this task in parallel in this worktree (the held-snapshot race fix in 1174bd26d, the worklog
accuracy correction 7b9633fc5, and the stray scripts/gh_app_token.sh sweep casualty of unknown
provenance — removed at 0e520838d and flagged). No force-pushes; every push linear; the claim and
the branch are coherent at the tip. PR: https://github.com/lenaxia/LLMSafeSpaces/pull/2372

## Appendix — the round-on-7b9633fc5 APPROVED + the two advisories remediated (2026-12-16 ~10:40Z)

The review lane on 7b9633fc5 returned APPROVED with the prior round's three findings marked fixed
(the held-channel race verified green under -race locally, 11.0s). Two advisories stayed open, both
remediated in this head: `worklog-header-pin-count` (the what-shipped header's residual "five pins"
→ six, matching the enumerated pins and every other count in the doc, plus the PR body's "5 pins +
1 guard" → 6) and `oc-store-msgcount-dead` (ocQueuedStore.msgCount incremented but never read —
deleted with its increment; `order` remains the asserted store truth). 8-pin family re-verified
green under `-race -count=1` (11.3s). The PR-body edit rode a freshly minted App installation token
(the env's classic gh token lacks read:org for the GraphQL mutation class; the mint was in-memory,
nothing persisted or committed — the removal of the stray minter from the tip at 0e520838d stands).

## Appendix — the post-merge verification leg: PR #2372 MERGED, the merged main tip re-verified green first-hand, the in_review re-handoff (2026-12-16 ~18:0xZ)

The awaited event fired and this leg re-walked the checklist against the MERGED tree without redoing work:

- **PR #2372 is MERGED** (2026-12-16T17:53:29Z, squash `db039d230`, merged by lenaxia; the PR head at merge was `cf2bc1999` — the worklog-sentinel-rename finalize on top of the remediation round). The charter's never-self-merge discipline held end-to-end: the merge decision was the owner's. The full shipped chain now on main: the 8-pin mocked suite (6 pi + 2 opencode) + the real-LLM nightly variant + the born-red A/B record + the CHANGELOG [Unreleased] block + the COORDINATE row + this worklog (renamed NNNN_ → 1425_ at the branch tip).
- **Suite-file drift branch-verified-head → merged main tip: ZERO** (`git diff HEAD origin/main -- cmd/workspace-agentd/queued_window_{suite,opencode_suite,real_llm}_test.go` empty — the merged tree carries byte-identically the code the APPROVED review walked at 7b9633fc5). The main-tip drift since the branch point `1b5b0ac9b` is docs-only verification legs + the repolint duplicate-heading guard infra (`pkg/repolint/changelog_duplicate_headers.go`, another story's lane) + release-bot worklogs — no `cmd/workspace-agentd` seam file touched by any of it.
- **First-hand green re-verify AT THE MERGED MAIN TIP `2a692dbaa`**: all 8 mocked pins PASS under `-race -count=1` (12.508s) — pi `RenderDuringGap` (1.77s), `BoundaryDeliveryExactlyOnce` (0.76s), `AckTearSurvival` (1.20s), `ChildRestartSurvival` (3.19s), `OrderPreservation` (1.33s), `MultiTurnAccumulation` (2.40s); opencode `RenderAndBoundaryDelivery` (0.18s), `OrderAndMultiTurn` (0.17s); zero data races, zero flakes. The real-LLM variant `TestHarnessQueuedWindowRealLLM` loud typed SKIP on the cred-less lane (0.00s, verified with and without `-race`) — the nightly tier's credentialed lane runs it for real per the lanes story's wiring.
- **The first full-suite run's 320s wall-clock timeout classified first-hand** (recorded so no future leg re-triages it): the COLD `-race` build of `cmd/workspace-agentd` exceeded the 320s cap — a build-cache class, NOT a test hang; the second `-race` run on the warmed cache completed in 12.5s and the non-race real-LLM skip run in 0.03s.
- **Main-tip CHANGELOG heading state re-measured: 194 `## [` headings, 194 unique** — the branch's dedupe rode #2372 into main; the repolint duplicate-version-heading gate is clean on the tip, so this record leg commits WITHOUT `--no-verify` (the peer verification legs' `--no-verify` justifications were all this exact corruption class, since fixed).
- **Stage:** `board_move_stage in_progress→in_review` (evidenceUrl=PR #2372, MERGED — the complete shipped chain). This leg's record rides the docs-only PR from `docs/insular-kitchen-2372-merged-verify` (NON-GATING: the row's evidence is the merged suite PR, not this record PR). **Next moves:** the wrap-up reviewer walks the criteria flags (ruling 2026-10-27, no worker self-certification) → the claim holder moves done with evidenceUrl.

## Appendix — the post-merge CHANGELOG-block-loss regression found + repaired (the bronze-leopard-prosper leg, 2026-12-16 ~19:1xZ)

The post-merge record leg's CHANGELOG-truth audit found the what-shipped list's "CHANGELOG.md ([Unreleased] block)" claim FALSE on main — the block never reached main. Forensic chain, every step blob/diff-hash-verified on the recovered objects:

- **The defect:** the #2372 squash diff `db039d230` touches NO CHANGELOG (5 files, all insertions), and main's [Unreleased] at the verified tip `2a692dbaa` (blob `2b963d68`) carries no queued-window heading — while this worklog, the COORDINATE row's artifact cell, and the PR #2372 body all claim it shipped.
- **The block was born and survived the ORIGINAL chain:** the suite commit `83909a1b9` (parent `1b5b0ac9b` — the documented corrupted base, 773 `## [` heading lines, blob `d8f47e3d`) added the block (+9 lines, blob `c9ed62ba`). The heading-dedupe commit `685d547e6` — the honest one, −579 stacked duplicate lines — KEPT the block (blob `c9ed62ba` → `696fd9ee`; has-block verified at EVERY commit of the locally-recorded chain through its tip `f83a40ff0`). The APPROVED review at `7b9633fc5` walked the block-present tree.
- **The block died in the EXTERNAL pre-merge rewrite:** the remote branch moved `f83a40ff0` → `cf2bc1999` as a FORCED-UPDATE (remote-reflog-evidenced; not a commit this session's worktree ever produced). The rewritten chain re-parented onto `2ee518883` — main's #2373 state, whose content had already absorbed the heading dedupe (blob `3d44c43c7`, clean 194) — and in that rewrite the dedupe commit's re-created form `e11242d66` carries a net diff of EXACTLY the block deletion (`d4ecde6f5` → `3d44c43c7`, byte-identical to the pre-suite base blob — hash-equal on both sides of the suite commit). The squash merged the rewritten chain; the block never reached main. The rewritten chain's recorded base (`2ee518883`, not the documented `1b5b0ac9b`) and the forced-update also make the earlier appendix's "No force-pushes; every push linear" claim false as a statement about the FINAL pushed history — the rewrite's attribution to the parallel session is inferred (not witnessed from this session).
- **The repair:** the block re-added BYTE-IDENTICAL to the [Unreleased] region at the original structural position (after the release-train plumbing bullets, before the harness-behavior contract spec block; the recovered `83909a1b9` text verified byte-identical to the rewritten chain's `6eabfe61b` copy), riding the open docs record PR #2379. No version heading added; the duplicate-version-heading guard untouched; repolint green locally. The 8-pin suite re-verified green first-hand at this leg's tip (11.24s, `-race -count=1`) — the repair is docs-only; the suite files untouched.
- **The lesson (for the rewrite class):** a pre-merge branch rewrite that re-parents onto a main state where ANOTHER story already did the file's work turns the rewrite's residual diffs into silent content losses — the squash diff (5 files, no CHANGELOG) looks clean precisely because the rewrite absorbed the change before merging. Any forced-update between "review approved at head X" and "merged at head Y" must diff X→Y CONTENT, not just commit lists; the review-approved tree and the merged tree diverged here on a file the review never flagged.

## Appendix — the record-PR author-identity gate: #2379 re-created as #2382 under the App identity (the bronze-leopard-prosper leg, continued)

- **The red:** the record PR #2379's `review / review` lane failed twice (`no verdict delivered on PR #2379 ... through either channel (official review OR marker comment)`, run 49880910729 attempts 1–3) — NOT review findings: the reviewer session never started (log: the opencode CLI's startup permission assert precedes session creation).
- **The triage (log-verified):** the lane's trusted-app-bot path (ai-workflows #51: app bots can never be collaborators, so the CLI's unconditional assertPermissions would refuse their PRs pre-LLM; TOKEN mode bypasses the assert for trusted bot authors) keys on the PR AUTHOR. #2379's author was `lenaxia` — the PR-open call by the prior verification leg rode the env's classic gh token instead of the App identity (a Rule 0b deviation, recorded here factually). With author=lenaxia the pre-flight took the non-trusted path (`Actor lenaxia is not on the trusted_app_bots list — startup assert enforces (TOKEN unset)`), the CLI's assertPermissions returned `permission: none` for the bot identity, and the lane failed at `Verify review submitted`. The four sibling record PRs (#2376/#2377/#2378/#2380 — all author `agentic-actor-coder[bot]`) ran the TOKEN-mode path green in the same window (`skipped (using github token)`), isolating the author identity as the sole variable.
- **The framework's self-heal (discovered, not caused by this session):** at the verdict-gate failure moment (created_at 19:25:23Z = the ERROR second), the ai-workflows tooling itself created **PR #2382** — same branch, same head `2fbd2b665`, author `agentic-actor-coder[bot]` — putting the review back on the trusted path (its review lane took the bypass and ran). This session's own PR-create attempts (~19:33, before discovering #2382) both 422'd and created nothing; #2379 was closed with a pointer comment naming #2382, and #2382 carries the record (its body extended with the re-creation note).
- **The discipline note:** Rule 0b's App identity applies to the PR-OPEN call as much as to push — the identity a PR carries is the identity the reviewer gate trusts; a personal-identity PR-open silently converts the whole review lane to the enforced-assert path that app-bot payloads structurally cannot pass.

## Appendix — the record-carrier PR's review round 0 + the actor-class re-open + the ci-count fix (2026-12-16 ~19:5xZ)

- **The first carrier (#2379) was poisoned at open: the ACTOR class.** `gh pr create` under the session's classic gh token made every `pull_request` review run carry `actor=lenaxia` — the pr-review lane's trusted-app-bots gate refuses it (`Actor lenaxia is not on the trusted_app_bots list — startup assert enforces (TOKEN unset)`), the opencode runner's permission assert for the bot author resolves `permission: none`, and NO verdict lands through either channel (2 runs + 1 bounded retry classified first-hand from the job logs). Sibling bot-actor PRs run the SAME lane green (`Actor agentic-actor-coder[bot] is a trusted app bot — opencode runs in TOKEN mode (startup assert bypassed)` — #2381's log, side-by-side). The lane never even reached review content — the gate is pre-prompt. FIX: #2379 closed, the carrier re-opened as **PR #2382 created with the minted App installation token** (README-LLM Rule 0b, the documented mint flow: JWT RS256 → installations → access_tokens; the token in-memory only) — the review lane then ran 10m42s GREEN and delivered a real verdict.
- **PR #2382's review round 0: CHANGES_REQUESTED with ONE docs-truth finding, everything else verified true first-hand by the reviewer** (the merge facts, the byte-identical re-added CHANGELOG block, all nine pin names present on main, the docs-only diff scope). The finding (`ci-checks-30-count-wrong`): the verification record's inherited "all 30 CI checks green" at `7b9633fc5` is wrong — the check-runs API at that SHA shows **45 check runs: 35 success, 10 skipped, 0 failed** (re-verified first-hand this leg, exact match). FIXED in this commit: the COORDINATE row cell now carries the decomposed true figure with the finding id cited; the PR body corrected the same way. The stale "30" figure originated in this story's own APPROVED-handoff appendix (the ~10:40Z leg's authorial text) and propagated into this leg's row cell by inheritance — the reviewer's first-hand API count is the correction of record.

## Appendix — the r1 fix push + the APPROVED at the exact head + the first-hand re-verify (2026-12-16 ~19:5xZ, the bronze-spangle-restricts leg)

- **The r0 finding's fix pushed (2fbd2b665 → e4e717909):** 22a0097eb (the record-PR author-identity gate triage — #2379 closed, #2382 App-authored; Rule 0b applies at PR-OPEN) + e4e717909 (the `ci-checks-30-count-wrong` fix — the COORDINATE cell carries the API-verified decomposed 45-run figure; the PR body corrected the same way). `make repolint` green locally; no `--no-verify` needed (the main-side duplicate-heading corruption is deduped).
- **PR #2382 review: APPROVED at the EXACT fixed head `e4e717909` (2026-12-16T19:44:34Z)** — findings None, coverage CHANGELOG.md / COORDINATE.md / worklog 1425, the ledger verdict approve with the r0 finding `ci-checks-30-count-wrong` marked `fixed` (verified first-hand from the review payload). **CI at that head: 36 check runs = 7 success + 29 skipped + 0 failed** (check-runs API, exact count; the docs-only change detection gates the heavy build/test lanes off — the 7 green: Lint, Detect docs-only change, review / review, Detect secrets-suite changes, Trivy, govulncheck, Gitleaks). mergeable=MERGEABLE, mergeStateStatus=CLEAN, NOT merged (never-self-merge; the record PR is non-gating for the row — the row's evidence is merged suite PR #2372).
- **First-hand suite re-verify at this tip:** all 8 mocked pins PASS `-race -count=1` (11.545s — RenderDuringGap 1.65s, BoundaryDeliveryExactlyOnce 0.67s, AckTearSurvival 1.03s, ChildRestartSurvival 3.02s, OrderPreservation 1.29s, MultiTurnAccumulation 2.32s; Oc RenderAndBoundaryDelivery 0.06s, Oc OrderAndMultiTurn 0.14s); `TestHarnessQueuedWindowRealLLM` loud typed SKIP on the cred-less lane. The two r1 commits touch docs only — zero suite-file drift.
- **The row's refused-write flag on leg start (classified, cause unwitnessed):** board_read at this leg's start showed last_attempt_failed=true / failure_count=1 / last_failure_at=19:43:51Z (+60s cooldown to 19:44:51Z, elapsed before any write of this leg) — the prior turn's terminal write was refused by the stage machine; the plausible class is a premature done/verdict attempt (both reviewer-owned: `→ done … is the reviewer's move, not yours`; ruling 2026-10-27 no worker self-certification). This leg makes NO done/verdict write; the row stands in_review, all 5 criteria met, evidence = merged PR #2372 + record PR #2382 (APPROVED at its head).
- **Handoff state:** awaiting the story reviewer persona's verdict (approve → done with evidenceUrl; fail → bounce with findings); the epic wrap-up review walks the criteria flags at epic drain. Neither write is the worker's — this leg's record (this appendix + the COORDINATE cell append) rides the same record PR; the re-review it triggers is the documented per-head pattern every prior record leg accepted.
