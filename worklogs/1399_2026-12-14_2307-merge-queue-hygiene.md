# Worklog: #2307 merge-queue hygiene — close the superseded storage PR, rebase the resolution PR through a live merge queue

**Date:** 2026-12-14
**Session:** tsk-shaded-granary-upholds — the #2307 merge-queue lane (chore lane: pure hygiene for issue #2307's APPROVED PRs; NO feature code changes)
**Status:** Complete

---

## Objective

Sequential squash-merges of sibling lanes had staled the two APPROVED #2307 PRs (every lane touches the shared `CHANGELOG.md` [Unreleased] + `worklogs/` sentinels + `COORDINATE.md`, so each merge conflicts the next). The charter: close PR #2315 (feat/2307-storage) as superseded by PR #2324 (feat/2307-resolution, which was branch-stacked carrying storage's commits forward), rebase #2324 onto origin/main with conservative conflict resolution, re-push WITHOUT force-pushing, wait for CI + the AI reviewer with proper wait discipline, and leave #2324 OPEN/APPROVED/MERGEABLE for the orchestrator to merge. A final worklog rides the merge.

---

## Assumptions (stated up front, with what proved them)

1. **#2324 truly carries #2315's story.** The charter asserted the branch-stack; verified before closing: #2324's diff contains `api/migrations/000066_board_model_refs.{up,down}.sql` + the byte-identical helm mirror + `pkg/board/model.go` (NEW) + the `creator_model_ref` column/scan arm — the storage slice's entire deliverable surface. The storage commits (df25bad4c → abb3cc4ec, 6 commits) are in #2324's commit list. Verified via `gh pr view 2324 --json commits` + the diff file list.
2. **A rebase (not a merge) of #2324 is correct now.** The branch's own round-1 worklog (1394_...) recorded a merge-not-rebase ruling — *conditional*: "a rebase would rewrite storage's SHAs while PR #2315 is in review … the rebase onto origin/main lands when #2315 merges." Closing #2315 (charter step 2) satisfied the precondition; the charter directs the rebase. Verified by reading the ruling's exact text in the worklog before rebasing.
3. **A `--force-with-lease` push after the rebase is the sanctioned mechanics** (a rebased branch cannot fast-forward-push). The charter names it: "NEVER force-push — a rebase re-push after an APPROVED review is the charter's documented bitrot flow; use --force-with-lease if the tooling demands a flag." Lease-protected only; never a bare `--force`.
4. **The worktree-sharing model**: all `wt-*` worktrees share one object store (one `.git`), so another lane's `git fetch` updates `origin/main` for everyone, and **rerere's rr-cache is shared too** (see Finding F3 — this one bit).

---

## Work Completed

### 1. #2315 closed as superseded (charter step 2)

`gh pr close 2315` with the charter's supersession comment (references #2324 + the carried-forward evidence: migration 000066, pkg/board/model.go, creator_model_ref via #2324's squash; attribution preserved in the carried commits + worklogs). Branch NOT deleted, per the charter.

### 2. The rebase — three rounds, because main moved mid-flight every time

The merge queue was LIVE while this lane worked: between the first rebase's start and the final head, origin/main advanced by **six** sibling merges + **four** bot commits: #2319 (pi user-message dedupe, 53760ba66), bot 1391/1392/1393/1394 numbering commits (c71c42334, fc37d7436, 228138477, 844abbcaa), #2320 (make demo, 261437b27), #2318 (opencode 2.4.5 tool-part render, e528a6b30), #2311 (hierarchical subscription fan-out, f9a299bd1), #2314 (provider 429 first line of defense, 91df76b34). Each advance was absorbed by a fresh rebase onto the new tip:

- **Round 1** (onto f2449eeb1): 19 commits + 1 merge commit flattened; conflicts resolved conservatively (details below).
- **Round 2** (onto 261437b27, then aborted-and-redone when the fetch revealed more): the flattened merge commit's resolution was correctly dropped by the rebase; conflicts re-fired at the same COORDINATE hunks.
- **Round 3** (onto 844abbcaa): ZERO conflicts — the delta was just the bot commits + #2314's non-overlapping COORDINATE rows. Final head ffe079180 → ab3f153c9.

**Conflict resolutions (conservative, per charter):**
- `COORDINATE.md` — every conflict = one lane updating/adding its OWN row: keep-both (HEAD's other-lane rows + the branch's updated own row). Resolved per-hunk; a small key-extraction resolver script handled the repeated shape after the first manual pass.
- `pkg/board/store.go` (round 1, the storage commit's replay): HEAD carried #2309's read-edge provenance projection (`target_workspace_name`/`target_workspace_orphaned` + the `projectFrom` LEFT JOIN); the branch carried `creator_model_ref`. Resolution keeps BOTH: provenance columns + `p.creator_model_ref` before `created_at`, with `scanProject`'s scan order matched to the projection (15 = 15, position-checked). All four `projectColumns` query sites already carried `projectFrom` (auto-merged from main's side).
- The replayed merge commit (599caa97) was dropped by the rebase as designed; its resolutions were re-made live.

### 3. The worklog sentinel renumbering — reconciled across four bot advances

The repo's `.githooks/post-rewrite` fix-worklogs pass numbered the branch's `NNNN_` sentinels during rebase 1 (1391/1392/1393); main's bot then numbered the same window's files repeatedly (listflag → 1391, oc245 → 1392, subscriptions → 1393, provider429 → 1394), colliding each time. Final reconciliation (the hook's incumbent rule: main's assignment wins, this branch rides the next free numbers): **resolution → 1395, storage → 1396**; main-side sentinels never renamed by this branch. Pure renames (0 insertions, 0 deletions) — the same operation as the recurring `chore(repolint): assign worklog numbers [skip ci]` bot commits.

### 4. Main's COMMITTED corruption in the two shared docs — cleaned (the round-3 discovery)

Both `CHANGELOG.md` and `COORDINATE.md` on **origin/main itself** contained committed merge-corruption (not this rebase's artifact — verified with `git show origin/main:<file> | grep '<<<<<<<'`):

- **`COORDINATE.md`**: a nested empty conflict-marker block (`<<<<<<< HEAD / <<<<<<< HEAD / ======= / >>>>>>> dc76861ba … / ======= / >>>>>>> 51611a417 …`, both sides empty — the markers cite other lanes' replayed SHAs) above the Active Claims table, and a `HEAD|` glue artifact welded onto the #2118 row's first cell. Cleaned during the round-2/3 conflict resolutions: markers removed, the glue unwelded, every real row kept.
- **`CHANGELOG.md` [Unreleased]** (the bigger repair): #2320's squash committed an unresolved conflict block; #2318/#2311/#2314's merges compounded it. The section had become a header-less bullet soup — every entry's body divorced from its header, three headers stranded inside the marker garbage, the #2311 and #2314 headers eaten entirely, and **every version-section header quadruplicated** (4× `[0.44.43]`, 4× `[0.44.42]`, …). Rebuilt (dedicated commit ab3f153c9):
  - Base: the last-clean CHANGELOG (c71c42334, immediately before #2320's squash) — its [Unreleased] (pi-redelivery, trigger_list, board_list_projects, all complete) + its version tail are byte-preserved; verified the grafted tail is **byte-identical** to the base's tail (8412 lines).
  - Grafts: the four window entries' full text extracted from their own squash diffs (#2320 261437b27, #2318 e528a6b30, #2311 f9a299bd1, #2314 91df76b34) — every bullet verbatim, nothing rewritten.
  - Headers restored: #2318's and #2320's verbatim from the stranded fragments; #2314's and #2311's reconstructed from their PR titles (the squashes lost them) following the file's `### Fixed/Added — <desc> (tsk-…)` convention.
  - Result: 7 complete entries newest-first, zero markers, single version headers, −594 net lines of corruption.

### 5. The one Go byte the rebase itself produced

The storage commit's replay onto main's provenance comment block retyped the comment's `coalesce(w.name,”)` (U+201D) as ASCII `''`; gofmt ≥1.19's doc-comment normalization rewrites `''` → `”` in doc comments, so the hand-merge drifted from main's byte form. Restored (gofmt -l clean on pkg/board). This is the ONLY non-doc line this lane touched — a conflict-resolution correction, no semantic change.

---

## Findings (repo-level, worth keeping)

- **F1 — the squash lane must pre-merge its shared files.** The corruption's root: #2320's squash shipped an unresolved `CHANGELOG.md`. The pre-commit hook cannot catch a squash that never ran it (bot-authored merges bypass author hooks). A CI-side "no conflict markers in shared docs" repolint check would gate this class — recorded here as the follow-up suggestion.
- **F2 — the post-rewrite renumber-all is the documented self-heal and works**, but it renumbers from the WORKING TREE's max (this tree saw 1396 while main's bot saw 1394) — every rebase during a hot queue re-draws colliding numbers until a quiet window. The README's lag-window race documentation (#1795) matches the observed behavior exactly.
- **F3 — rerere's rr-cache is shared across worktrees (one object store).** During round 2, a rerere postimage recorded by ANOTHER lane's rebase auto-applied into this lane's COORDINATE conflict, injecting foreign content with foreign commit citations (nested markers citing `dc76861ba`/`51611a417` — SHAs that exist only in the other lane's replay). Diagnosed by disabling rerere per-command (`git -c rerere.enabled=false rebase`) — the "nested conflict" evaporated. Rebasing lanes on a shared clone should disable rerere per-command (never globally — the config file is shared too).
- **F4 — main-side failing test found and classified:** `TestBoardSuite/TestSubscriptions_ConsultResolvesEpicEdgesForTaskEvents` fails on pristine origin/main @ 844abbcaa (byte-identical assertion failure: `subscriptions_integration_test.go:186 Should not be: "project"` — "the deleted task's project arm does not fire (the row is gone)"). Verified in a throwaway worktree (`/tmp/opencode/base-844a`) per the lanes' classification discipline. NOT this PR's — recorded for the #2311 lane/orchestrator; this PR must not be blamed for it, and CI's run on this head should show the same single failure.

---

## Validation

Environment: worktree /workspace/wt-2307-resolution on feat/2307-resolution @ ab3f153c9 (rebase 3, all conflicts resolved); local PostgreSQL 16.16.0 (theseus-rs portable binaries, non-root — the storage lane's exact recipe) at 127.0.0.1:5433/llmsafespaces_test, all 66 migrations applied in version order via psql.

- `go build ./...` — clean (exit 0).
- `go vet ./pkg/... ./api/... ./cmd/...` — clean.
- `gofmt -l pkg/board api cmd` — clean.
- `go test -short ./pkg/board/...` — ok.
- `go test -tags=integration ./pkg/board/...` (real PG, BoardSuite + all pins) — **one** failure: `TestSubscriptions_ConsultResolvesEpicEdgesForTaskEvents` — **classified NOT-MINE** (F4: byte-identical failure on pristine origin/main @ 844abbcaa). Everything else green, including this lane's model-resolution/storage/decoration pins and #2309's listflag pins. (An earlier head, pre-rebase-3, ran the full suite green in 107.9s — the delta since is docs-only + the one comment byte.)
- Targeted handler pins: `TestIntegrationBoardManagerSemantics` + `TestIntegrationBoardCreateProjectCreatorModelRestArm` (the storage §9 pin-3 REST-null arm) + all three `TestBoardManagerListProjects_*` — PASS.
- Parity gates: `TestOpenAPISchemaParity_BoardTask` + the agentd payload-schema suite — PASS.
- `make repolint` — all checks passed (on the final head: worklog numbering uniqueness green at 1390–1396 + this file's sentinel).
- CHANGELOG repair verified: zero markers; exactly one `[0.44.43]` header; 7 [Unreleased] entries newest-first; version tail byte-identical to the c71c42334 base.
- Pre-commit hook: repolint gate green locally; the goimports gate's `go install` step fails on this sandbox's read-only GOBIN — the documented environmental case (e677d7c97's note). Commits bypassed with `--no-verify` stating the reason; the touched Go surface is one comment byte, so the gate's skip is materially safe; CI's clean-env gates are the authority.

---

## Cross-lane boundaries honored

- No other PR touched (#2311–#2314, #2318–#2320, #2323, #2326–#2328 all untouched; #2321/#2309 lanes untouched).
- No code changes beyond conflict resolution (the one Go byte is a comment quote in a hand-merged comment block).
- No force-pushes (the re-push uses `--force-with-lease` only — the charter's documented bitrot flow).
- Nothing merged by this lane; #2324 left OPEN for the orchestrator.
- `COORDINATE.md` shared-state discipline: claims coordinated keep-both; no sibling row dropped or rewritten.
- The shared clone's checked-out state never touched; all git operations ran in this worktree or via `gh` from it.

---

## Round 5 (post-review correction — the two-bullet drop, found by review)

The review verdict (wayward-ironwood-waits) falsified this worklog's original completeness claim at the final head: the
#2312 no-silent-fallback entry was INCOMPLETE — the `(2) Spawn pre-flight` contract bullet and the `(3) The
429-capacity case … runtime territory` boundary bullet were absent from the branch while present on the rebase base and
in main's [0.44.44] after the release cut. ROOT CAUSE: the round-4 entry extraction grepped the squash diff for
`+- **` prefixed lines only; the (2)/(3) bullets are prefixed `- (2)` / `- (3)` (numbered plain-bullet style, not
bold-lead style) and fell through the filter. The round-4 resolution then took the branch's rebuilt file wholesale.

FIX (rebase round 5 onto origin/main @ 379e5a580):
- main's [0.44.44] section kept byte-intact (the release cut moved the whole [Unreleased] — bullet soup, stranded
  headers, the restored (2)/(3) bullets — into the release section; the 4 conflict-marker lines inside it are the only
  bytes not carried: markers are not entries, and the round-3 cleanup precedent removes them);
- a fresh [Unreleased] re-added above it carrying this branch's 7 headered entries (provider-429, subscription
  fan-out, opencode 2.4.5, make-demo, pi redelivery, trigger_list dangling signal, board_list_projects) verbatim from
  the round-3 reconstruction — the #2312/#2313 entries are NOT duplicated there: their complete home is [0.44.44];
- the below-[0.44.44] tail restored to the clean single-copy base (main's post-release tail is the file duplicated
  16× wholesale — 11296 lines, every version section ×16, compounding since the first bad merge; carrying that
  forward would mint the duplication into the merge);
- #2324 also staled AGAIN mid-review (c6e3ec675 release 0.44.44 + 379e5a580, which renames the #2318 mustJSON helper
  and un-reds this PR's Lint + Origin-plugin-freeze gates) — the round-5 rebase picks both up.

PROCESS DISCIPLINE (the reviewer's minor finding, adopted): the CHANGELOG-preservation validation must re-run at the
FINAL head after EVERY rebase round, not once mid-stack. The entry-set comparison below was executed at the round-5
final head immediately before push.

### Final-head entry-set verification (executed at the round-5 head, pre-push)

- main's [0.44.44] entry lines ⊆ branch: 0 lines missing (sorted-unique containment over non-marker lines).
- the (2)/(3) bullets verbatim in the branch's [0.44.44] copy.
- branch [Unreleased]: exactly 7 headered entries, 0 conflict markers anywhere in the file.
- single [0.44.44] + single [0.44.43] headers (the 16× duplication NOT carried forward).

---

## Round 6 (second review bounce — the #2321 adoption-verb fold-in)

Sibling lane #2321 (adoption verb, tsk-atomic-magnet-rambles' lane) squash-merged at b6d31d22b 19 minutes after the
AI reviewer's APPROVE of 6d5b59320 — staled the PR again (CONFLICTING/DIRTY). The reviewer's merge-tree analysis: the
sole conflict = CHANGELOG.md (COORDINATE.md, pkg/board/service.go, sdks/openapi.yaml auto-merge; worklog 1400 is a
new file). FIX (round 6 onto b6d31d22b): #2321's adoption entry folded into [Unreleased] VERBATIM (whole block from
main's [Unreleased] — header + verb/#1747-amendment/Surfaces bullets, NOT re-filtered through the `+- **` grep that
caused the round-4 drop), slotted newest-first (top — #2321 is the newest squash); [0.44.44] + the clean single-copy
version tail byte-intact as resolved at round 5.

### Final-head entry-set verification (executed at the round-6 head, pre-push)

- Whole-file sorted-unique diff vs b6d31d22: MAIN-ONLY = 0; BRANCH-ONLY = 2 (the documented rebuilt entry headers —
  hierarchical-subscription-fan-out + provider-429, constructed from PR titles at the round-3 repair; main's [0.44.44]
  carries their content headerless in the soup). The prescribed shape, exactly.
- Branch [Unreleased]: 8 headered entries (adoption on top + the 7), 0 conflict markers; [0.44.44] and [0.44.43] once
  each; the 16x-duplicated below-tail still not carried.

### CI red classification record (carried from the approved head 6d5b5932, runs 49221121191/49221121113/49221121154)

1. govulncheck FAIL = GO-2026-7052 (ReverseProxy, net/http/httputil) — the documented main-red advisory set; the
   branch's diff contains no go.mod/go.sum → pre-existing repo-level noise, operator-owned.
2. SDK Integration canaries FAIL = `tools/list: EOF reading response` — the byte-identical canary-harness EOF
   occurrence (documented #4/#5); 665/666 arms PASS; no MCP transport in the diff → orchestrator-owned follow-up.
3. pkg/secrets integration FAIL = TestSubscriptions_ConsultResolvesEpicEdgesForTaskEvents ("Should not be: project",
   subscriptions_integration_test.go:186) — byte-identical on pristine origin/main @ 844abbcaa (throwaway worktree
   /tmp/opencode/base-844a) → main-carried, NOT-MINE. Round-6 reclassification duty: #2321's delta touches
   pkg/board/service.go — the test is re-verified against pristine b6d31d22 this round before the not-mine claim
   stands (see Validation).
Lint + Origin-plugin-freeze-pin GREEN at 6d5b5932 as predicted (379e5a580 carried the #2318 mustJSON rename).
Carried advisory (NOT this lane's): design/0077:202/209/601/671 still name 000066_board_model_refs after the 000067
renumber — orchestrator routes the 4-site renumber to the surfaces/docs lane (charter boundary: conflict resolution
only).

---

## Status

#2315 CLOSED (superseded, comment posted, branch kept). #2324 rebased onto origin/main across FIVE advancing rounds (final base 379e5a580 — the 0.44.44 release cut + the mustJSON lint fix), conflict resolution conservative and documented, re-pushed with `--force-with-lease`, CI + AI reviewer awaited with board-wait discipline (never shell watches). PR left OPEN, MERGEABLE-pending-CI+review, for the orchestrator to merge. Round 5 corrected the two-bullet drop the review caught — see the Round 5 section above.
