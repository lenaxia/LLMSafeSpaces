# Worklog: the harness-behavior contract rev 3 — the #2385 render-side correction incorporated (tsk-robust-kelp-endures)

**Date:** 2026-12-17
**Session:** the spec story's post-recovery continuation — verify the recovered REV-2 contract's state on main, incorporate the owner's #2385 CORRECTION (the empty-turn class is render-side, not delivery-side), hand the story to review
**Status:** Complete

---

## Objective

The task's deliverable (`docs/harness-behavior-contract.md`) had already reached main — rev 1 via #2364, the orchestrator's B1–B11 rewrite via #2381, and the REV-2 restoration via #2389 (the recovery lane's byte-faithful transplant after the 2026-12-16 wedge killed the authoring session mid-verification; worklog 1428). The task description carried one directive the merged doc did NOT yet reflect: the owner's **CORRECTION (2026-12-16, #2385)** — the IC-1 'empty turn' class's mechanism is RENDER-SIDE, not delivery-side; the delivery-loss hypothesis is withdrawn; the fix is chartered as tsk-western-tiara-rambles. This session's objective: verify the merged doc against the three acceptance criteria, incorporate the #2385 correction as rev 3, and hand off.

---

## Work Completed

### 1. State verification (the recovery accepted, the correction gap identified)

- Reset the lane worktree onto origin/main (7c711b06e): the stale uncommitted pre-wedge restoration (the +404/−110 working-tree copy without the #755 re-point) was discarded — main's #2389 version is canonical (the recovery worklog documents the r1 review's #755 re-point as landing AFTER the uncommitted restoration; main carries the 4-site #755-primary form).
- Verified main's REV-2 doc against the charter's acceptance bars: 9 behaviors (B0–B8) × 2 in-tree harnesses (§3 matrix) × 4 seam levels (per-behavior ownership tables + §2.9), per-behavior assertion/owning-layer/pinned-class/tier, the complete 16-class §4.1 traceability, and §6 naming the executable suite per behavior per tier — all present.
- Grepped the merged doc for the correction's markers (`2385`, `western-tiara`, `transformHistory`, render-side): ZERO hits — the correction was not yet incorporated. That gap was the leg's work.

### 2. The #2385 correction verified in-tree before writing

- `frontend/src/api/messages.ts`: `ContractMessage` (lines 10–37) carries NO `error` field; `transformHistory` filters `m.type === "user" || m.type === "assistant"` (the type valve — `model_switch` dropped unconditionally) and ends with `.filter((m) => m.parts.length > 0)` (line 82 — the zero-part error bearers dropped).
- `frontend/src/pages/ChatPage.tsx` (~1102–1106): the LIVE surface renders contract-ERROR events as `{ parts: [{ type: "error", text: "⚠️ <reason>" }] }` — errors surfaced live, erased on history reload. Matches the owner's finding verbatim.
- `pkg/session/contract_gen.go:216–221`: `Message.Error *Error json:"error,omitempty"` — "an assistant Message's Error field … deliberately NOT a PartType". The wire's honest failed-turn shape is zero parts + the error field.

### 3. Rev 3 applied (doc-only; 17 targeted edits, one commit)

- **Header**: rev-3 status line (the correction's scope + the withdrawal + the tsk-western-tiara-rambles charter), date bump; `Affects` gains `frontend/src` (`api/messages.ts` transformHistory + `pages/ChatPage.tsx`'s live SSE error surface); the failure frame carries the corrected-mechanism note.
- **§0.1**: new paragraph — the class keeps teaching after the fact; the correction stated with the in-tree drop sites; the delivery-loss hypothesis withdrawn; IC-3 keeps its delivery-loss characterization.
- **§1.2 L4 row**: `transformHistory` named the level's history read-path component (the #2385 drop site) + the preservation pins added to the level's truth surfaces.
- **B1 pinned class**: the zero-part precedent annotated with the corrected mechanism (delivered + persisted verbatim; the session surface stayed blind via a render-side drop; not a delivery loss).
- **B2**: statement gains the render-side ownership sentence (error-bearing zero-part messages + model_switch are delivered/persisted verbatim; the history transform must PRESERVE both; the history error bubble must match the live SSE error surface); interface assertion gains the #2385 render arm; pinned class carries the full mechanism with the exact in-tree sites; the L4 ownership row becomes the class's OWNING level; the completing-suite note names the chartered pins born-red on the reload-drop shape.
- **§2.9 B2 row**: the preservation arm + the live/history error-bubble parity added to the interface-level render arm; pins point at tsk-western-tiara-rambles.
- **§4 IC-1 row + §4.1 row 1**: mechanism corrected (RENDER-SIDE, delivery-loss hypothesis WITHDRAWN, IC-3 distinct); the level column re-pointed **L4 OWNS** (transformHistory preservation + live/history parity), L1/L2 retained; the fix column cites #2313/#2314 + the upstream filing + the CHARTERED render-side fix (tsk-western-tiara-rambles, the owner's proposed fix verbatim). §4.1 preamble notes the rev-3 re-point.
- **§5 rule 2**: born-red discipline gains the history-reload error-drop shape (B2/L4).
- **§6**: B2 tier-1 cell + the L4 row gain the history-preservation pins (chartered, born-red on the #2385 shape).

### 4. Ledger updates

- `CHANGELOG.md`: `### Changed` entry under the topmost `[0.44.52]` section (the repo's operative convention — worker entries ride the topmost versioned section; the release train relocates).
- `COORDINATE.md` row 226: artifacts + status refreshed — REV 2 marked MERGED (with the #2389 recovery provenance), REV 3 open (the #2385 correction summary), date 2026-12-17.
- This worklog.

---

## Key Decisions

- **Main's #2389 version is canonical; the local pre-wedge copy was discarded.** The recovery worklog states the uncommitted restoration predated the r1 #755 re-point; main has 4 #755-primary sites, the local copy 3 sites citing only #1959. A restoration that edits is not a restoration — but the canonical form is the RECOVERED+REVIEWED one on main, and this leg's job was the correction on top of it, not a re-litigation.
- **The correction lands as rev 3 of the contract, not as a re-spec.** The owner's directive frames it as a correction to THIS document's class-1 mapping (the task description's CORRECTION section is addressed to this story); the minimal honest edit re-points the owning assertion to the render seam and withdraws the delivery-loss hypothesis while keeping IC-3 distinct — exactly the correction's own boundary.
- **L4 OWNS class 1; L1/L2 arms stay.** The correction says "Class 1's contract behavior lives at the RENDER SEAM" — the doc now names L4 the owning level (§4.1 row 1) and B2's L4 arm the owning assertion, while B1/B2's execution-seam arms (typed translation, admission, classifier) remain as the persistence-side arms that make the error survive to the render seam. The fix itself is NOT specced here beyond the charter pointer (the owner's proposed fix verbatim is tsk-western-tiara-rambles's deliverable; this doc pins the BEHAVIOR, per §7's non-goals).
- **Validation rule (README-LLM #7 assumptions):** every in-tree claim in the correction (the missing `error` field, the `parts.length > 0` valve, the type valve, the live ⚠️ error bubble, `Message.Error` deliberately not a PartType) was grepped and read at its file:line BEFORE the doc edits; the board state of tsk-western-tiara-rambles (backlog, project platform-defects-1213, #2385 in title) verified via board_read.

---

## Blockers

None. Hand-off: PR open → review lane → APPROVED (never self-merge); the epic's remaining executable-suite stories (tsk-glassy-sitar-snorts, tsk-tidal-stallion-sings, tsk-sacred-corridor-pricks, tsk-torrid-poncho-verifies, tsk-ivory-musket-generates) are unaffected by this correction — the suites' B2 render-arm row already points at the chartered pins.

## Hand-off addendum (2026-12-17, the post-recovery turn)

- **Rebase onto the moved main**: origin/main gained `df5841bb8` (the D6-wake's review-round PR #2380 squash) while the lane sat; the rev-3 commit replayed cleanly (no CHANGELOG conflict — our entry rides the top of [0.44.52], main's restored D6 entry preserved at its [0.44.51] slot); the rebased head `0a5905af3` force-with-lease-pushed over the pre-rebase `31d73dcd2` (same content, new parent).
- **Citation re-check post-rebase**: the D6-wake citation stays `#2365` (the original PR; #2380 is its review round) — row 12 verified against main's CHANGELOG/commit trail before the rebase.
- **The stage move executed**: `board_move_stage → in_review` with evidenceUrl = PR #2397 (the claim-token guard passed; the lease extended to 07:29Z).
- **CI green on the rebased head**: Lint, govulncheck, review/review, Gitleaks, Trivy, docs-only-detection all PASS; every build/test lane SKIPs (docs-only). PR #2397 is MERGEABLE.
- **Live instance of class 5's shape (recorded, not blocking)**: `subscribe_board(story/tsk-robust-kelp-endures)` returned 404 `session "f8745aa707c042d48255259c8589e9ce" not found` — the platform-injected session identity is unresolvable by the subscription surface (the auto-resume note flagged a platform infra event this turn). The in_review wake machinery + the orchestrator drive the verdict regardless; the D6 manager-facing wake (#2365) now covers the hung-worker case this session class lived in. The wait declaration itself is refused from in_review BY DESIGN (the doc's own §4.1 row 4) — no board_wait declared.

**Status: in_review — awaiting the review lane's verdict (APPROVED → merge; never self-merge).**

## Recovery leg (2026-12-17 ~16:37–16:5xZ, the platform-infra-event session)

The hand-off above did not survive the session: a **platform infrastructure event** interrupted the lane mid-flight and the board's lease machinery recorded the death (failure at 16:42:56Z, failure_count 4, the row demoted **claim-less to backlog**, cooldown expired 16:50:56Z). What the event interrupted, what survived, and what this leg did:

- **Interrupted**: the post-rebase push had landed (`351b8f8d0` force-with-lease over `d6f4c8b35`, PR #2397 head) and the CI watch was in its first poll — the turn died inside the bounded watch, not mid-write. The worktree emerged clean with exactly ONE leftover: the pre-commit hook's staged worklog renumber (`NNNN_…2385-render-side-contract-correction.md → 1435_…`), uncommitted because the hook stages the fix and the session died before the commit that carries it.
- **Committed the renumber**: `351b8f8d0`'s successor carries the staged rename verbatim (`chore(repolint): assign worklog numbers [skip ci]`, 100% similarity — the same convention main's `33fbbe09c` applied to the 2387-tier-lanes worklog). The branch rides main's repolint tip `33fbbe09c`; the rebase that produced the current two-commit lineage (`21a70a463` rev 3 + `c2894bcc6` hand-off) was verified content-equivalent to the old PR head (`d6f4c8b35`): `git diff d6f4c8b35 c2894bcc6` shows ONLY what main gained between `df5841bb8` and `33fbbe09c` (the 2387 Makefile/tests-harness files + its worklog) — no doc drift.
- **CI adjudication on the old head**: PR #2397's review lane FAILED at `d6f4c8b35` (run 49995931650, job `review / review`, step **"Verify review submitted"**) — **no verdict review was posted** (the PR's review API holds exactly one review, the 06:51:41Z APPROVED at `0a5905af3`), and the run's own `Dispatch recovery (#1844)` step SKIPPED. Classified the **verdict-delivery infra class** (the recurring review/review delivery refusal), not a finding — the carried APPROVED stands.
- **The dropped-synchronize class, live instance**: the `351b8f8d0` push produced **ZERO workflow runs** at that head (check-runs 0, no branch runs past `d6f4c8b35`) — GitHub dropped the synchronize event (#1844's exact predicate; the run-watchdog's cron delivery is 5–15 of 144 daily ticks, so its net was not cast this window). This leg's push (the renumber + this worklog + the COORDINATE refresh) re-fires `pull_request: synchronize` for a fresh review round on the final head; if the event drops again, the documented lever is `pr-review.yml`'s `workflow_dispatch` (`pr` input = 2397 — the fault-comment + CI re-dispatch job; the AI review round itself is pull_request-event-only, so a re-push is the round-bringer).
- **Board posture, recorded honestly**: the row sits in **backlog, claim-less** — the stage machine refuses a direct `backlog→in_progress` move ("not enumerated in the machine"; the claim is the orchestrator dispatch's verb, `board_rearm_story` is failed-terminus-only), so the `→ in_review` stage move rides the **re-drive's fresh claim**, not this session. The charter token authorizes in-flight writes only; one guarded attempt with it is made at leg end for the record, expected to 409 `claim_token` (per the standing rule: on 409, stop and re-read — the re-read is this row's state).

**Status: backlog (claim-less) — the repo-side work is complete and handed off; the re-drive re-claims, moves in_review with PR #2397, and the review lane's verdict on the final head governs the merge.**

## Re-drive leg (2026-12-18, the fresh claim — tsk-robust-kelp-endures)

The re-drive arrived as predicted: a fresh orchestrator dispatch minted a new claim (`358365d8…`, stage `in_progress`, attempts reset 1, failure_count 0), and this leg picked the story up from the recorded posture.

- **The worktree re-created**: `/workspace/wt-harness-behavior-spec` was gone with the dead session (the branch `docs/harness-behavior-contract-spec` survived pushed at `b37d634d9`, origin-matching); `git worktree add` restored it byte-identical — zero deliverable drift.
- **The rebase onto the moved main**: origin/main gained `016706ce1` (**PR #2403 — the B1 send/settle totality suite, the contract's FIRST completing suite**) and `9591d40d6` (the 429-filing session-5 worklog) since the branch base `33fbbe09c`; the four-commit lineage replayed clean onto `9591d40d6`.
- **The traceability refresh the rebase surfaced (the one content change of this leg)**: #2403's landed suite makes the doc's §6 B1 tier-1 citation stale-by-success — the row now cites `tests/harness/sendsettle` `TestHarnessSendSettleTotality` as the LANDED executable (verified in-tree before writing: the suite file's header, the 11 `taxonomy()` entries, the legs × taxonomy × 2-policies matrix walk, the zero-silence ledger, the adapters' exported `pi.ScriptedHarness`/`opencode.ScriptedHarness` doubles, and `make harness-behavior-tier1`'s sendsettle line at Makefile:716), beside the existing seam pins; the tier-2 cell states the matrix is mocked-deterministic (B1's real-LLM evidence stays per-turn inside `HarnessLongchainEndurance`). Every other §6 row re-checked: B3/B4/B5/B6 suites remain queued (their README rows still say so — no drift).
- **The stage move**: `board_move_stage → in_review` with evidenceUrl = PR #2397, riding this re-drive's claim.
- **The review round**: the carried APPROVED (`0a5905af3`) predates the renumber + this leg; the push re-fires `pull_request: synchronize` for a fresh verdict at the final head (the review lane is pull_request-event-only — a re-push is the round-bringer, per the recovery leg's documented lever). The deliverable's substance is unchanged by this leg (one §6 citation cell + the records).

**Status: in_review on the rebased head — the review lane's fresh verdict governs the merge (never self-merge).**

## Review r1 remediation leg (2026-12-19, the update-merge freshness pass)

The update merge of origin/main (16ee053db + 0986d6ccc) landed PR #2417 — the render-side fix this rev charters as pending — so the review lane's r1 (run on the merged head 0986d6ccc) filed ONE docs-truth finding: the doc's present-tense drop-valve/chartered/born-red claims at :3/:18/:86/:164/:179/:342/:390/:394/:418/:434/:441 contradict the tree they ride on (a suite author following §5 rule 2 would write born-red pins that are born-green).

**Verified first-hand against the merged tree before fixing:** `ContractMessage` carries the `error` field (`frontend/src/api/messages.ts:36`), the `.filter((m) => m.parts.length > 0)` valve is GONE — replaced by the zero-part/envelope-preserving valve (`messages.ts:124–131`, the row returns null only when `!envelope && !zeroPart`), the preservation pins are green (`messages.test.ts:215`, `:234`), the history error bubble renders via `TurnFailureMarker` (`MessageBubble.tsx:171`), and #2417 is merged on main (ef6087938). The `model_switch` arm alone remains open — `messages.ts` has NO `model_switch` reference at all (the type valve still drops it), verified by grep.

**The fix (the reviewer's stated cost):** a rev-3 addendum — the status header gains the ADDENDUM block naming the landed state and its citations, and all eleven sites are re-pointed (in place, keeping the original rev-3 wording as the correction's history): the landed arms now cite #2417's code/pin anchors, born-red is stated as demonstrated-pre-#2417, and ONLY the `model_switch` preservation arm remains chartered under tsk-western-tiara-rambles.

**Status:** re-pushed for the re-review round — the verdict on the new head governs the merge.
