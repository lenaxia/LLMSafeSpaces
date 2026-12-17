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
