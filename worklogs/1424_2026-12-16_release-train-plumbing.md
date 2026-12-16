# release.yml: the npm first-publish E404 and the post-re-tag release 422 — both late-stage registry failures now fail loudly with remediation (lookup-then-create-or-update + registry-state classification)

- **Task**: tsk-lunar-bunker-thirsts
- **Date**: 2026-12-16
- **Worker**: orient-toolbar-pearls
- **Status**: code + born-red pins complete; token rotation is an owner-side action (runbooked in README-LLM §15 — see §6)

## 1. Provenance

Evidence (2026-12-14, release v0.44.47, run 49390556829): two late-stage failures blocked a train whose images/chart had already published:

| # | symptom | bare error |
|---|---|---|
| 1 | npm SDK publish PUT | `'@llmsafespaces/sdk@0.44.47' is not in this registry` (E404) — the NPM_TOKEN cannot exercise the publish path; npm reports a publish PUT the token cannot exercise with **E404, never 401/403** |
| 2 | GitHub Release creation, after the tag was deleted and re-pushed for a lint re-run | `HTTP 422: Validation Failed` — a manual API call had to complete the release |

## 2. Mechanism (npm leg)

npm's publish PUT takes one of two paths, and a token defect on either produces the IDENTICAL bare 404:

- **Existing package**: `@llmsafespaces/sdk` IS on the registry (`npm view` → `0.40.1` verified from the sandbox, 2026-12-16). A token that cannot see/write it gets the masquerading 404 (#1918's original finding).
- **First-publish path**: a NEW package under `@llmsafespaces` needs **package-creation rights** — a scope-level grant on the granular token. A token scoped to individual packages cannot exercise this path; npm again answers E404 "is not in this registry".

The preflight (added in #1918) hard-fails on an invisible package — correct for the existing-package case, but a FALSE POSITIVE for a genuine first publish (npm cannot list a package that does not exist, and exposes **no introspection endpoint that proves creation rights**). And since 2026-12-11 the runner's npm-10 stopped registering `access ls-packages` (the regression skip added for v0.44.39), so on v0.44.47 the preflight silently skipped and the PUT's bare 404 was the only signal.

## 3. Mechanism (release leg)

The #1918 re-run guard probes with `gh release view` — which resolves `/releases/tags/{tag}`, matching only PUBLISHED releases. In the delete-and-re-tag flow two states read as "missing" to that probe while `POST /releases` 422s (Validation Failed / `already_exists`):

1. a **DRAFT** release with the same tag_name (drafts are not published → the tags/{tag} endpoint misses them);
2. a release object that **outlived its deleted tag**.

Probe says missing → bare create → 422 → job red, attach step never runs.

## 4. Fix

### npm leg (`publish-typescript-sdk`)

- **Preflight classifies registry presence first**: `npm view @llmsafespaces/sdk version` (unauthenticated metadata read) → `REGISTRY_STATE=existing|first-publish`.
  - `existing` + invisible in ls-packages → loud mis-scope error (unchanged #1918 text).
  - `first-publish` + invisible → EXPECTED: loud banner naming the package-creation requirement, **exit 0** — the publish PUT is the only true test (no positive pre-proof exists in npm's API).
  - Auth-fail detection unchanged (works on both paths).
- **Publish step wrapped** (last loud gate when the preflight is regression-skipped): any `not in this registry` signature is classified via the same presence probe and converted into the matching remediation — `::error::` naming package-creation rights, BOTH fix paths (scope-level granular grant, or pre-create the package), `NPM_TOKEN`, and the re-run; non-E404 failures stay loud without a false E404 diagnosis.
- **sdk-outcome** warning text names both fix paths.

### release leg (`create-release`)

**Lookup-then-create-or-update**, idempotent across BOTH retry shapes:

- Authoritative probe: the REST release LIST — `gh api "repos/${GITHUB_REPOSITORY}/releases?per_page=100" --jq '.[] | select(.tag_name == "v…") | "\(.id) \(.draft)"'` — drafts included, no dependency on the git tag's existence.
- Existing release → update in place; `draft: true` → **also published** (`--draft=false`) — this workflow never creates drafts deliberately, a draft with our tag is leftover state from a partial attempt.
- No release → `gh release create --verify-tag`; on failure, re-lookup: release exists NOW → recover through the update path (422 race or invisible draft); 3 attempts; unrecoverable → exit 1 LOUD with the post-re-tag remediation (`git ls-remote --tags origin refs/tags/v…`, re-push or `workflow_dispatch`, re-run).
- The #1918 same-tag re-run contract preserved: probe-before-create, edit-before-create, `--verify-tag`, `--clobber` on upload.

## 5. Born-red pins (TDD: written first, run RED against the pre-fix tree)

| pin | what it executes | born-red evidence |
|---|---|---|
| `pkg/repolint/release_first_publish_loudness_test.go` | the REAL publish step's run block vs a stub npm replaying the VERBATIM v0.44.47 404 text; stub pins `npm publish --access public` + `npm view @llmsafespaces/sdk version` argv | pre-fix: exit 1, zero remediation markers; post-fix: first-publish → `::error::` + `package-creation` + `NPM_TOKEN` + `pre-create`; existing-invisible → mis-scope text; clean publish stays silent-green |
| `pkg/repolint/release_retag_idempotent_test.go` | the REAL create step's run block vs a stub gh playing the release state machine per case (the stub runs the script's own `--jq` filter through REAL jq end-to-end) | pre-fix: post-re-tag-422-draft exits 1 bare; post-fix: recovers via list lookup + `--draft=false` edit with the loud narrative; create-lost-race recovers; unrecoverable failure exits 1 LOUD (`git ls-remote` text) |
| `TestReleaseWorkflow_NpmPreflightScriptBehavior` (extended) | the REAL preflight block; stub npm extended to play `view` + a `first-publish` case | pre-fix: first-publish case → mis-scoped ERROR exit 1 (the false-positive); post-fix: exit 0, no `::error::`, banner present |
| `TestReleaseWorkflow_CreateReleaseReRunIdempotent` (extended) | structural: the REST release-list lookup and `--draft=false` are REQUIRED legs of the guard | pre-fix: both assertions red; post-fix green; view-probe/edit-order/`--verify-tag`/`--clobber` invariants preserved |

**A/B on the same pins** (release.yml only reverted to `HEAD`, test files held fixed):

```
pre-fix : 4 pins FAIL — 32 failing assertions (TestReleaseWorkflow_NpmPublishLoudRemediation,
          _NpmPreflightScriptBehavior, _CreateReleasePostReTagIdempotent, _CreateReleaseReRunIdempotent)
post-fix: ok  github.com/lenaxia/llmsafespaces/pkg/repolint  6.544s
full pkg/repolint suite: ok 38.304s; gofmt clean; go vet clean
```

## 6. The token-rights fix itself — owner-side, runbooked

The npm token cannot be rotated from this workspace: minting a replacement requires the npmjs.com account (no npm credentials exist in the sandbox; `NPM_TOKEN` is a write-only repo secret). The package is NOT absent (0.40.1 published), so pre-creation is unnecessary — the fix is the **granular-token regrant**: Read-and-write on the whole `@llmsafespaces` scope (scope-level grants carry package-creation for new packages), update the repo secret, `gh run rerun`. Runbooked verbatim in README-LLM §15 ("Registry credentials for the SDK legs — npm token rights") and emitted automatically by the new remediation text on the next red leg — the next train either goes green or fails LOUDLY with the same instructions, never bare.

## 7. Review round 0 (PR #2373) — two findings, both fixed forward with born-red legs

| finding | class | fix | born-red leg |
|---|---|---|---|
| `retag-edit-failure-swallowed` | correctness | both `update_release` call sites guarded (`\|\| { ::error:: …; exit 1; }`) — a failing `gh release edit` can no longer be swallowed into a green step (a DRAFT left unpublished/invisible was the v0.44.47 incomplete-release state, silent) | `edit-fails-probe` + `edit-fails-recovery` stub cases: edit fails (HTTP 502) → exit 1 LOUD on both update-path call sites (pre-fix: exited 0 silently on the probe path) |
| `release-list-page1-cap` | robustness | `release_state` fetches with `gh api --paginate` — a ~194-release repo has old tags beyond page 1 and the workflow_dispatch re-release flow targets exactly those; a page-1-capped lookup missed, the create 422'd, and the bare error misdiagnosed "NO release present" | `old-tag-beyond-page1` stub case: page 1 returns 100 filler releases, page 2 the target — found + completed in place (pre-fix: single page, missed, bare 422 chain); the stub pins the `--paginate` argv shape (pre-fix: stub exit 64) |

Structural legs updated to require the paginated spelling (`gh api --paginate "repos/${GITHUB_REPOSITORY}/releases`) in both the retag pin and the extended #1918 re-run-idempotency pin. A/B for the round: on the round-0 head (28098dc3c) the hardened stub turned the whole retag family red (the --paginate argv pin + the two edit-fails cases); post-fix all green — full pkg/repolint suite ok, gofmt/vet clean.

## 7b. Review round 0 re-verify (10:24Z/10:30Z) — verdict APPROVED; two advisory findings fixed forward

The review lane re-reviewed the round-0-fix head (6d6023809): both blocking findings verified fixed (ledger `status=fixed` on both, born-red legs confirmed), verdict **approve**, delivered twice (10:24:53Z and 10:30:51Z; the `review / review` check-run itself concluded failure on its "Verify review submitted" step despite the posted APPROVED reviews — review-lane machinery, not a PR finding, recorded here for the evidence trail). Two advisory (non-gate) findings, both real and both fixed in this leg:

| finding | class | fix |
|---|---|---|
| `changelog-unreleased-claim` | docs-truth | the commit/PR claimed a CHANGELOG [Unreleased] deliverable but the block held no release-train entry (the only content change was the mechanical duplicate-heading collapse) — the entry is NOW present at the top of `[Unreleased]` (both legs, #2368, the owner-side token runbook pointer), matching the claimed record |
| `retag-test-duplicate-paginate-check` | style | the retag pin carried two identical `strings.Contains` conditions on the paginated spelling back-to-back (the second unreachable as an independent signal) — the first now checks the LOOKUP EXISTS in any spelling (`"repos/${GITHUB_REPOSITORY}/releases` path substring), the second stays the pagination requirement |

Re-A/B of the split pair (release.yml swapped under the fixed test, three trees): (A) merge-base release.yml — line 76 red, no-lookup born-red restored; (B) lookup-present-but-unpaginated — line 76 SILENT, line 79 + the stub's `--paginate` argv pin red (the discriminating case the old pair could not express); (C) current head — all green. Full pkg/repolint suite ok 37.5s, gofmt clean, go vet clean. (Process note: the first A/B attempt was invalid — `sed` writing in place truncated release.yml and a stash briefly reverted the test edit; both mistakes caught by their own red outputs, redone with temp files and no stash; recorded as the lesson, not hidden.)

## 7c. Final evidence leg — the re-verify head fully green; handoff re-affirmed (11:16Z)

The re-triggered runs on the re-verify head (7f991be28): PR Review run 49777800198 (10:42:40Z) completed success in 8m54s — the third APPROVED verdict (10:51:16Z) posted CLEANLY, the 10:24/10:30 "Verify review submitted" machinery failure did not recur; CI run 49777799844 concluded **success** at 11:13:13Z — 35 checks pass, 0 fail, `mergeStateStatus: CLEAN`, `reviewDecision: APPROVED`, PR #2373 mergeable. Successor-session re-verification of the tree: working tree clean at 7f991be28, gofmt/vet clean, full pkg/repolint suite ok 37.0s, origin/main unmoved (merge-base = 1b5b0ac9b).

A failure was recorded against the board row at 11:03:51Z (failure_count 1) with NO corresponding failed GitHub run on the head at that timestamp — assessment: a review-lane completion/machinery attempt (the row's stage never left in_review, and the only machinery failure in the window was the 10:12-run episode already superseded by the clean 10:51 re-run). Recorded here so the flag has a disposition; the handoff stands on the clean evidence.

## 7d. Successor-session re-adoption — the 11:50:21Z flag dispositioned; handoff re-affirmed (11:55Z)

A SECOND failure was recorded against the board row at 11:50:21Z (failure_count 2, last_attempt_failed) ~2 minutes before this successor session adopted the row (session 4ec6b05a72b141e8926cdf621c770767; the row went to cooldown 11:52:21Z and was re-adopted at exactly that instant — lease renewed to 12:37:23Z, claim token unchanged 68a81a74-…). Disposition, same method as §7c: `gh run list` on fix/release-train-plumbing shows NO run of any workflow created after 10:42:40Z (the four runs on the re-verify head all completed success), no new review or comment landed after the 10:51:16Z APPROVED, and the row's stage never left in_review — nothing on the GitHub side failed in the 11:50Z window, so the flag is board/review-lane machinery again, not a PR finding.

Successor-session re-verification (11:53–11:55Z): working tree clean at c6e5fc9d6 (= origin/fix/release-train-plumbing, the [skip ci] docs leg); gofmt clean, go vet clean, full pkg/repolint suite **ok 36.9s**; origin/main unmoved (merge-base = 1b5b0ac9b, fetched fresh); PR #2373 OPEN, mergeable, `reviewDecision: APPROVED` (third verdict 10:51:16Z), CI 49777799844 success 11:13:13Z. The row's acceptance criteria remain unchecked — per ruling 2026-10-27 (tsk-copper-refectory-generates) a story worker cannot self-certify its own criteria (`setCriteriaMet` self-certification is refused); flag-walking is the reviewer's → done preparation. Handoff re-affirmed at in_review; the successor session waits on the merge (board_wait pr_merged #2373).

## 7e. Post-merge verification leg — PR #2373 MERGED; first-hand green re-verify at the merged main tip; handoff re-armed at in_review (19:20Z)

PR #2373 MERGED at 17:49:34Z (squash `2ee518883` onto main) after the third APPROVED review (10:51:16Z) — the row sat open at in_review through the merge. At 19:06:51Z this third successor session re-adopted the row (fresh claim, `claim_incremented_attempts`, lease renewed): the re-claim reset the stage to **in_progress** — board mechanics of a lapsed lease, not a new failure (no failed run, no new review; the feature PR was already merged). The deliverable itself is therefore DONE and ON MAIN.

Fidelity + green verification at the merged main tip `2a692dbaa` (this session, first-hand):

- **Squash fidelity**: `git diff 7f991be28 origin/main --` over the six delivered files (release.yml, the four release pin/test files, README-LLM §15) is **EMPTY** — the squash carries exactly the approved head's content (main's delta since the branch point is other tasks' worklog/docs legs only).
- **gofmt clean; go vet clean** (`./pkg/repolint/`).
- **Full pkg/repolint suite ok 41.4s** (`-count=1`).
- **Targeted run of the four release-pin families: 22/22 PASS units (18 subtest legs + 4 family tests), 0 FAIL** (counted from the `-v` output; round-0 docs-lane finding fixed — an initial 23/23 label miscounted the package-level sentinel, the same claim shape corrected per review on tsk-copper-archer-rushes) — `NpmPublishLoudRemediation` (first-publish 404 → package-creation remediation; existing-invisible → mis-scope; clean publish silent-green; non-registry failure loud without a false E404 diagnosis), `NpmPreflightScriptBehavior` (incl. the first-publish banner, not a false mis-scope error), `CreateReleasePostReTagIdempotent` (all 8 legs: draft 422 recovery, same-tag edit-in-place, fresh create, create-lost-race, BOTH edit-failure guards, old-tag-beyond-page1 via `--paginate`, unrecoverable-is-loud), `CreateReleaseReRunIdempotent`.

Branch mechanics: the feature branch `fix/release-train-plumbing` is fully consumed by the squash merge — rebasing its 6 commits onto main would duplicate merged content, so per the docs-leg convention this leg rides a fresh branch off the merged main tip (`docs/lunar-bunker-2373-merged-verify`); the worktree's task charter pointer (`fix/release-train-plumbing`) is historical.

Still open (owner-side, unchanged from §6): the granular **@llmsafespaces-scope token regrant** so the next train's first-publish path exercises real credentials — the workspace cannot rotate `NPM_TOKEN` (write-only secret); the new remediation text will emit the runbook verbatim on any red leg until then. Handoff re-armed at **in_review** with this leg as the evidence packet; the acceptance criteria remain reviewer-walked at → done per ruling 2026-10-27 (no self-certification).

## 8. Notes

- The publish leg stays **fail-soft** (`continue-on-error`, #1918) — the loudness is in the log/annotation surface, the release conclusion stays owned by the container artifacts.
- `npm view` is unauthenticated for public packages — the classification cannot itself fail on a dead token (by design; auth-fail detection stays with `access ls-packages`).
- The retag stub validates the script's jq filter shape (`select(.tag_name ==`) AND applies it through real jq — a respelled filter fails the stub's argv pin.
- No release train was cut or re-run for this task (workers never cut trains); live verification lands on the next tagged release.
