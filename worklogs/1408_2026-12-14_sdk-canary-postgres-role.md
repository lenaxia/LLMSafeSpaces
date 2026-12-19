# Worklog: The SDK Integration lane's red 2026-12-14 — the role-root FATALs are the healthcheck's probe identity, the day's red was the MCP scanner bug (fixed on main), and the gate that verifies the init contract

**Date:** 2026-12-14
**Session:** tsk-spatial-deckhand-invokes (board: platform-defects-1213, epic: live-observed platform defects 2026-12-13)
**Status:** Complete — gate upgraded + authenticated pre-flight landed with born-red pins; PR opened (never self-merge)

---

## Objective

The SDK Integration (live API canaries) lane (ci.yml `sdk-canary`) was red on unrelated main PRs all day (13 red jobs, 2026-12-14 08:54→13:18Z), each carrying `FATAL: role "root" does not exist` from the postgres service container. The charter's evidence read that signature as "the container boots failing with role-root (x4) then tears down — the harness never reaches the canaries," hypothesizing a container startup race or a lost init env. Deliverables: root-cause the signature against the postgres image's POSTGRES_USER/init contract, health-gate the lane on a verified-ready postgres, and prove the lane stable on the PR head.

## The sweep: every red job failed the SAME canary — after postgres was up

All 13 red sdk-canary jobs today share ONE failure line, and it is not postgres:

| Job (id) | Failed at (UTC) | Failure |
|---|---|---|
| 151508482013 | 08:54 | `FAIL tools/list: no error: EOF reading response` — Total: 26 passed, 1 failed |
| 151527051292 | 09:43 | same |
| 151533538969 | 09:47 | same |
| 151552351611 | 10:08 | same |
| 151572741057 | 10:42 | same |
| 151587866681 | 11:08 | same |
| 151592584690 | 11:15 | same (this is the #2305 demo re-land run — its main push run 151608232047 failed the same way at 11:41) |
| 151608232047 | 11:41 | same |
| 151623361386 | 12:08 | same |
| 151632485391 | 12:21 | same |
| 151637626912 | 12:30 | same |
| 151665577135 | 13:15 | same |
| 151668093238 | 13:18 | same |

The lane's actual red is the **MCP stdio scanner bug**: `tools/list` responses exceeding the fixed scanner buffer surfaced as `EOF reading response` (bufio.Scanner returns false on BOTH true EOF and ErrTooLong, and the send path mislabeled the latter as EOF). **Already fixed on main at `35bfe32ab`** ("fix(canary,mcp): raise the stdio response scanner cap and stop mislabeling ErrTooLong as EOF", #2337, merged 13:05Z — run 49292946251 green on main, PR run 49287179728 green). Every red head today pre-dates that fix on its own tree; the sibling worklogs (tsk-wayward-whistle-sweeps 1406, tsk-sappy-council-endures) already classified the same cross-lane red. The lane NEVER failed to reach its canaries — 26 of 27 suites passed in every red job, after postgres was up and serving.

## Root-causing the role-root signature (charter criterion 1)

Job 151632485391's teardown dump (the "Print service container logs" step) carries the full evidence:

- **91** `FATAL: role "root" does not exist` lines — the first at **12:14:05**, initdb having completed at **12:14:01** (`PostgreSQL init process complete; ready for start up`), the last at **12:21:41** (teardown). Spacing ≈5s for the WHOLE job lifetime = exactly `--health-interval 5s`.
- The postgres image's init contract held the entire time: `POSTGRES_USER=llmsafespaces` / `POSTGRES_DB=llmsafespaces` were wired (initdb created role+db; `migrate up` connected; the API served; all 26 API-facing canary suites ran). **No lost-env, no boot race happened.**
- The signature's true source is the service gate itself: `--health-cmd pg_isready` (no `-U`). Docker runs the health command inside the container **as its default user (root)**, and pg_isready puts the **current OS user** into its startup packet when no `-U` is given. Postgres logs one FATAL per probe — the role root genuinely doesn't exist — but still answers pg_isready "accepting connections" (exit 0). So the gate passed and the job proceeded, spraying 91 lines of triage-redirecting noise per job. The charter's "x4 then tears down" was a partial read of one dump's tail (6 FATALs in the last 26s alone); the full count is 91, spanning boot-to-teardown, benign but poisonous to triage.

## The fix (charter criterion 2) — a gate that verifies the init CONTRACT

Two layers in ci.yml's `sdk-canary` job:

1. **Service health gate, role-pinned:** `--health-cmd "pg_isready -U llmsafespaces -d llmsafespaces"` — FATAL-free once initdb created the role (the probe target now exists), and — unlike the bare spelling — it FAILS the container if the POSTGRES_* init env is ever lost (probing a role that doesn't exist vs one that does is visible to the server's response). `--health-start-period 30s` gives initdb's temp-server window (socket-only; TCP probes are refused during it) headroom on slow runners without burning `--health-retries 10`.
2. **Explicit authenticated pre-flight step** — `Wait for postgres (authenticated health gate)`, placed BEFORE `Run DB migrations` (so migrations AND every canary run behind it): a 30×2s loop of `PGPASSWORD=changeme psql -h localhost -p 5432 -U llmsafespaces -d llmsafespaces -Atc 'SELECT 1'` — a FULL authentication (psql completes what pg_isready's startup packet never finishes; pg_isready exits 0 on any server response, including role-not-exists rejections, so only the psql probe PROVES role+db+password), fail-loud after 60s with the container state dumped.

**Born-red pins** (pkg/repolint/sdk_canary_pg_health_gate_test.go, structural yaml.v3 — spelling-proof, comment-blind by construction): `TestSDKCanary_PostgresHealthGateAuthenticatesAsTheInitRole` (health-cmd must be pg_isready AND name `-U llmsafespaces`; start-period and retries must exist; POSTGRES_USER/POSTGRES_DB wiring pinned) and `TestSDKCanary_AuthenticatedPreFlightGatePrecedesMigrations` (the PGPASSWORD+psql+SELECT 1 gate must exist, fail-loud, and precede "Run DB migrations"). Born-red record: on the pre-fix config both pins RED (`health-cmd "pg_isready" does not probe as the init role`, `lost --health-start-period`, `no authenticated postgres pre-flight gate before "Run DB migrations"`); post-fix GREEN; the pre-fix run IS the un-gated-config reddening the charter asks for.

## Verification (charter criterion 3) — on the PR

- Local: repolint suite green (38s); gofmt/vet clean; ci.yml parses (yaml.safe_load).
- CI: the PR head carries the MCP scanner fix (branch off post-fix main), so the lane is expected GREEN — the SDK Integration job on the PR head plus a workflow_dispatch re-run of the same head give the two-green-runs stability demonstration (re-running a previously-red OTHER head would NOT demonstrate de-flaking: those heads carry the pre-fix MCP scanner in their own trees — their red was in-tree, not environmental).

## Honest scope notes

- `continue-on-error: true` on the job is pre-existing deliberate policy (comment: flip once the workspace-creating scenarios run against the kind cluster) — untouched; today's run-level greens came from it while the job itself went red.
- The role-root FATAL class is now structurally impossible to reintroduce silently: the pin names the probe role; reverting to bare pg_isready reddens it.

## Post-fix lane verification (criterion 3: lane green, stable across 2 runs)

| Run | Head | SDK Integration job | role-root FATALs | Gate line | Canaries |
|---|---|---|---|---|---|
| 49313300619 (pull_request) | `5cdb8c25f` | 151752274378 | **0** (was 91/job) | `postgres verified-ready (authenticated as llmsafespaces) after probe 1` | **job total 808 passed / 0 failed** (MCP canary suite **169/0**, was 26 passed/1 failed — the suite that killed the day's 13 red jobs) |
| 49319753099 (workflow_dispatch, same head) | `5cdb8c25f` | 151776305297 | **0** | `postgres verified-ready (authenticated as llmsafespaces) after probe 1` | **job total 808 passed / 0 failed** (MCP canary suite 169/0) |

Both runs' SDK Integration lane **success** (the MCP suite's 169/0 includes the canary that killed all 13 of today's reds — my head carries main's `35bfe32ab` scanner fix). PR: **#2341**.

Note on the charter's "re-run of a previously-red head" option, honestly scoped: the previously-red PR heads (slot-gate, s8-3-nudge, agent-config …) each carry the PRE-fix MCP scanner in their own trees, so re-running those refs re-fails their own MCP canary regardless of this lane's gate — their red was their tree's bug, cured only by rebasing onto main. The 2+ stable green runs on this head are the deliverable's alternate (and sufficient) demonstration.

## Acceptance criteria ledger

1. **Role-root signature root-caused with evidence** — MET: 13/13 red jobs today failed at the MCP canary `tools/list: EOF reading response` (26/1), NOT at postgres boot; the 91 FATALs/job run boot→teardown at the exact `--health-interval 5s` cadence from the unauthenticated `--health-cmd pg_isready` probe (pg_isready names the container's OS user `root` in its startup packet); the POSTGRES_* init env was intact (initdb completed 12:14:01, role llmsafespaces created, API + 26 suites ran against it).
2. **Health gate on a verified-ready postgres** — MET: service `--health-cmd "pg_isready -U llmsafespaces -d llmsafespaces"` + `--health-start-period 30s` + `--health-retries 10`, PLUS the explicit authenticated pre-flight step (`psql SELECT 1` as llmsafespaces, fail-loud, before `Run DB migrations`) — migrations and every canary now run behind a proven role+db+password contract.
3. **Lane green, stable across 2+ runs** — MET (table above): two success runs on the PR head, both job-total 808/0 canaries (MCP suite 169/0) with a clean (FATAL-free) postgres log.
4. **Born-red pin** — MET: `pkg/repolint/sdk_canary_pg_health_gate_test.go` structural yaml.v3 pins — RED on the pre-fix config (both tests, run before the ci.yml change), GREEN post-fix; reverting to bare pg_isready, dropping --health-start-period, deleting/moving the pre-flight gate, or dropping the POSTGRES_USER/POSTGRES_DB wiring reddens them.

---

## Correction (2026-12-14, review round 2): the §fix claim "FAILS the container if the POSTGRES_* init env is ever lost" is FALSE

The reviewer (github-actions bot) flagged it in both rounds (`5cdb8c25f`, `d8d320158`) and libpq
confirms: `internal_ping` (upstream `fe-connect.c`, REL_16_STABLE) returns `PQPING_OK` for any
SQLSTATE other than 57P03 — "Any other SQLSTATE can be taken to indicate that the server is up.
Presumably it didn't like our username, password, or database name." A probe against a
lost-init-env postgres surfaces `FATAL: role "llmsafespaces" does not exist` (SQLSTATE 28000)
and STILL exits 0 — role-pinned or bare alike. The claim appeared in the §fix bullet above, the
ci.yml service comment, the CHANGELOG bullet, the pin-file header comment, the COORDINATE.md
row, and the PR body; all reworded in the follow-up commit to the accurate rationale: the
role-pinned probe buys FATAL-free healthy-state logs and a self-documenting probe target —
nothing more — and the genuine init-contract catcher is the authenticated psql pre-flight step
(full role+db+password auth, fail-loud), which is present and pinned. Appended, not rewritten,
per the append-only worklog convention.

Also carried and fixed in the same commit (review round 2 advisories): the hand-picked worklog
number (`1408_`) moved to the `NNNN_` sentinel per the Worklog Requirements convention (the
post-merge bot assigns the sequential number; COORDINATE.md row updated to match), and the
thrice-spelled anonymous job-shape struct in the pin helpers collapsed into one named
`sdkCanaryJobShape` type. No shipped behavior changed; both pins re-verified green after the
rewordings and the rename.

---

## Post-merge disposition (2026-12-15): the 20:50Z CHANGES_REQUESTED audit on the merged head — the rebase residue, and the Correction note's scope claim corrected

The 2026-12-14 20:31:46Z merge of PR #2341 carried a head the final APPROVED round never saw. The
approved head was `7a6cb86a2` (reviewed 17:37Z: "all three carried advisories verified fixed ... the
`NNNN_` worklog sentinel with no stale `1408_` references"); a further rebase onto main@`ae2941d1e`
(producing `ae6990ffd`) landed between that review and the merge, and its CHANGELOG/COORDINATE
conflict resolution STACKED both sides instead of taking the reworded side:

- **CHANGELOG.md**: the merged tree carried BOTH the pre-correction bullet (the false "FAILS the
  container if the POSTGRES_* init env is ever lost" claim) AND its corrected twin — a
  self-contradicting duplicate pair at :974/:976; plus ~9k stacked duplicate `## [` version headings
  (12097 at the head — the re-add of the release-bot heading block the conflict carried on both
  sides). The release bot's compounding edits then took main's CHANGELOG to ~96,769 headings before
  the 22:48Z janitor commit (`45017cd48`, "collapse the stacked duplicate headers") restored
  structure: main is now 194 headings / 0 duplicates.
- **COORDINATE.md**: the merged tree kept the PRE-correction row (false fragment + the `1408_`
  reference); the reworded row was dropped. (The `1408_` reference is valid TODAY — the post-merge
  bot assigned exactly that number to this worklog — but the false fragment stood.)
- **ci.yml + pin-file header**: the rewordings SURVIVED the rebase (the audit verified them sound),
  as did the gate itself, both born-red pins, and the `sdkCanaryJobShape` rename.

The audit's three findings, dispositioned on the post-merge-truth PR (branch
`fix/sdk-canary-post-merge-truth` off main@`a5395f6a8`):

1. `changelog-heading-explosion` — the dedupe already landed on main (`45017cd48`); the audit's
   missing piece was the guard. Added `pkg/repolint.ChangelogDuplicateVersionHeadingsCheck` (wired
   into `cmd/repolint` + the Lint job): any repeated `^## [` heading text in CHANGELOG.md (outside
   fences) is a failure. BORN-RED on the genuine artifact: the corrupted merged head's CHANGELOG
   yields **11,907 violations** (12097 headings − 190 distinct texts), report citing #2341; clean
   main (194/0) and this PR's tree pass. Fixture-pinned and live-tree-pinned
   (`TestRepolint_ChangelogNoDuplicatedVersionHeadings`) per the audit's fix cost.
2. `ci-862-pg-health-cmd-lost-env-claim` — the stale false bullet DELETED from CHANGELOG.md (the
   corrected bullet stands); the COORDINATE row's false fragment reworded to the libpq-accurate
   rationale.
3. `coordinate-stale-worklog-ref` — the `1408_` reference is correct post-numbering (see above);
   the row's reword keeps it.

**Correction-note scope claim corrected (this note's purpose):** the Correction section above says
the claim "appeared in the §fix bullet above, the ci.yml service comment, the CHANGELOG bullet, the
pin-file header comment, the COORDINATE.md row, and the PR body; all reworded in the follow-up
commit." That was TRUE at the reviewed head `7a6cb86a2` and FALSE at the merged head `ae6990ffd`:
the intervening rebase preserved only the ci.yml-comment and pin-file-header rewordings, stacking
the stale CHANGELOG bullet and the stale row back alongside their corrected twins. The PR body's
"the rewording landed in the ... CHANGELOG bullet, ... COORDINATE.md row" claim likewise held only
at the reviewed head. The merge shipped the residue; this disposition removes it.

Charter impact: none of the four acceptance criteria are touched — the lane root-cause, the
health-gate + authenticated pre-flight, the two-green-run verification, and the born-red pins all
landed and were verified on the merged head (the audit re-confirmed them sound). This leg is the
docs-truth cleanup the audit requested.

---

## Post-merge-truth PR verification (2026-12-15): PR #2358 — all lanes green, review APPROVED, hand-off

The disposition landed as **PR #2358** (`fix/sdk-canary-post-merge-truth` off main@`a5395f6a8`,
head `ed5f89098`): stale false bullet deleted, COORDINATE row reworded,
`ChangelogDuplicateVersionHeadingsCheck` born-red + wired, this worklog's disposition note.

CI on the PR head (run 49631666019, all 35 non-skip checks **pass**, 0 fail):

| Evidence | Value |
|---|---|
| SDK Integration (live API canaries), job 152869039156 | **pass** 8m10s — **job total 808 passed / 0 failed** (Go 245 / Python 200 / TypeScript 194 / MCP canary suite **169/0** — the suite that killed all 13 of the red day's jobs at 26 passed/1 failed); **0 role-root FATALs** (was 91/job); `postgres verified-ready (authenticated as llmsafespaces) after probe 1` |
| Lint, job 152854147193 | **pass** 6m29s — `ok  CHANGELOG.md carries no duplicated version headings` (the new guard, live) |
| review / review | **pass** 11m16s |
| Frontend / Test full+short / govulncheck / Trivy / gitleaks / ABI / coverage 71.6% | pass |

**Review: APPROVED at 2026-12-15 19:59:16Z on head `ed5f89098`** (verdict approve, zero
merge-gating findings). The reviewer independently re-verified the born-red magnitude on the
genuine artifact (11,907 violations = 12,097 − 190 distinct, report citing #2341), the janitor
commit `45017cd48` (96,769 pre-janitor headings collapsed), and the merge commit. One advisory
docs-truth finding recorded (`mcmt-185-violation-count-docs-truth`): the pin's evidence comment
misstated the born-red count as "189 violations" (the count of duplicated TEXTS, not the check's
per-line violations = 11,907) — corrected in the follow-up commit with the arithmetic spelled out.
PR remains open, **never self-merged** — hand-off at APPROVED.

The charter's SDK Integration criterion now has its long-run record: green with 808/0 job canaries (MCP suite 169/0) and
a FATAL-free postgres log on PR #2341's two runs (2026-12-14), and green again on the
post-merge-truth PR #2358's head (2026-12-15) — the gate has held across three runs on two heads.

---

## 2026-12-16 leg: PR #2358 MERGED — the merge truth, the lane green on main, the shipped guard's first live catch, and the post-approval re-creation's second COORDINATE-row residue

**PR #2358 MERGED 2026-12-16T07:24:25Z as `b98ed50df`** (squash of `aa9e070872` — the branch
tip the squash actually carried; how that tip came to differ from the approved head is fact 3's
subject — 3 APPROVED rounds). The 2026-12-15 record above ends "PR remains open, never
self-merged — hand-off at APPROVED"; the merge is the reviewer's act that followed it. This leg
records the merged-tree truth on three facts that record could not yet see:

1. **The lane's fourth green run — first on the merged main tree.** Run `49706756927` @
   `13092dc89` (push 03:03:39Z), SDK Integration job `153126669275` **success**
   (03:23:43→03:31:49Z): the role-pinned gate + authenticated pre-flight live on main, zero
   role-root FATALs. The charter's verification deliverable is now green on two PR heads (#2341
   x2, #2358) AND the merged tree.

2. **The shipped guard's first live catch.** Main's next completed run `49743508902` @
   `1b5b0ac9b` (07:24:50Z) is RED at Lint (`FAIL changelog duplicate-version-heading check`) and
   both Test jobs (`TestRepolint_ChangelogNoDuplicatedVersionHeadings`,
   `TestRepolintBinary_InvokesNewRules` — the live-tree pins). Bisected by heading count per
   commit and reproduced with the shipped binary at a tip worktree: the 07:23–07:24Z merge train
   stacked the CHANGELOG version-heading block TWICE — `a93183e21` (#2365's squash) took it
   194→387 headings, then `8b1ec31b8` (#2366's squash) 387→773; the tip measures **773 headings /
   193 duplicated texts / 579 duplicate heading lines** (the shipped check renders the first 10
   + "... and 569 more", leading with `## [0.44.49] - 2026-12-15` x4 at :977–:980). The
   `ae6990ffd` pattern re-created by two squashes in one train; every inter-train run was
   concurrency-cancelled, so `49743508902` is the first full main-tree check that could see it —
   and the guard the 12-14 audit asked for caught it at 07:26:42Z. The SDK Integration job in
   that run was SKIPPED (0s, upstream red) — the lane is NOT red; its four-green record stands.

3. **Residue #2: the bot's post-approval branch re-creation reverted this task's COORDINATE
   row; the squash carried the re-created tree unchanged.** The approved head `ef3997476`
   carried the row fully corrected (libpq-accurate gate rationale + the disposition tail). What
   shipped is NOT a squash of that head (this paragraph's first draft claimed exactly that, and
   round 1 corrected it — see the correction note below): the squash's source was
   `aa9e070872` — the branch re-created POST-approval (commits `013bc1f118` → `93f041837` →
   `aa9e070872`, parented on main@`ea68e7bad`, author/committer agentic-actor-coder[bot],
   committed 07:24:11–12Z, i.e. ~10.5h after the last approval at 2026-12-15T20:50:58Z), and
   `git diff aa9e070872 b98ed50df` is EMPTY — the squash carried the re-created head
   tree-identically, introducing nothing itself. The divergence from the approved head's tree
   is in the re-creation: `git diff ef3997476 aa9e070872` spans 50 files (+11227/−125;
   CHANGELOG.md +6780/−32 = 6,812 changed lines, mostly main's own post-approval entries), and
   among them THIS row reverted to the PRE-disposition text (the false "FAILS the container if
   init env is ever lost" fragment + a stale "lane-green CI verification in flight on the PR"
   tail) while the CORRECT ci.yml comment, pin-file header, and worklog survived (verified:
   main's worklog 1408 is byte-identical to `ef3997476`'s; the row is not). Unlike the 12-14
   `ae6990ffd` incident, NOTHING was stacked here — the re-creation took main's side outright
   and the corrected row is simply gone; the residue class is the one the 12-14 audit already
   named: a POST-APPROVAL BRANCH PUSH (the `caaa524a1`/`ae6990ffd` class), not a squash, and
   not a conflict stack. This leg restores the corrected row and extends its tail with the
   merge truth.

**Disposition:** the CHANGELOG stack's repair belongs to the squashing lanes — entry relocation
PR #2370 (tsk-quaint-lumber-snorts; its head still measures the stack), release-bot compounding
class PR #2373 (tsk-lunar-bunker-thirsts); the review lane already classifies main's red as
pre-existing/not-diff-related for docs legs (#2371's review did so explicitly). This leg's delta:
worklogs/1408 (this section) + the COORDINATE row restore. No code, no ci.yml, no CHANGELOG.md
edit — a leg edit there would collide with the owning lanes' in-flight repair.

**Review round 1 correction (2026-12-16, pre-merge):** the review lane's docs-truth finding
`worklog-1408-squash-source-misattribution` (CHANGES_REQUESTED on `fd61dfcf1`, 11:36:59Z) — the
leg's first draft attributed the row resurrection to "the conflict resolution ... inside the
squash itself" and named `ef3997476` as the squash source. Both wrong; verified first-hand and
reworded in place (the record was unshipped): squash-of-`aa9e070872` + the post-approval
re-creation as the divergence point, with the tree-diff evidence, dropping the both-sides
analogy (main's side won outright). The finding's risk is the point of the fix: the permanent
record must point the next residue audit at post-approval branch pushes, not at the squash
operation. Every other claim in this leg verified first-hand by the reviewer (merge facts, the
lane's fourth green run, the guard's first live catch, the 194→387→773 bisect, the
773/193/579 counts, worklog byte-identity, the row-restore fidelity).

---

## 2026-12-16 merge-record leg: PR #2375 MERGED — the record leg itself is on main; first-hand re-verify at the tip with the CHANGELOG repair shipped

**PR #2375 MERGED 2026-12-16T17:56:09Z as `0f7c2d4bb`** (the squash carrying the approved head's
changes exactly: its diff vs the merge parent `952ed49c4` is the two task artifacts only — this
worklog's leg section plus the row restore — and those artifacts are byte-identical from
`d00af54a9` through `0f7c2d4bb` to the tip. Mechanism stated precisely, per the round-0 review
finding `worklog-1408-squash-tree-identity`: the squash's TREE is NOT the approved head's
(`23555f74` vs `5fd71024`) — main had moved 4 other-lane legs past the branch base `1b5b0ac9b`
while the PR awaited merge — so the residue-audit test here is diff-vs-MERGE-PARENT (clean, 2
files), never diff-vs-approved-head (which measures 15 files of main's own interim legs). The
r1 lesson inverted: "tree-identically" names the diff test, and the wrong test raises false
residue alarms). The leg's full review cycle: CHANGES_REQUESTED round 1 at 11:36:59Z on
`fd61dfcf1` (the single docs-truth finding `worklog-1408-squash-source-misattribution`, fixed by
`b78426821` at 11:47:08Z), then two `review / review` workflow failures (runs `49789300617`,
`49790217680` — the workflow's pre-flight collaborator assert returned "permission: none" for
`agentic-actor-coder[bot]` while the App's PR-body/comment writes succeeded, so no verdict could
ever be submitted — infra, not a verdict), re-triggered per the documented lever by the
tree-identical empty push `d00af54a9`, whereupon **APPROVE** landed at 12:18:05Z on that exact
head ("the two PR Review run failures are the assert-gap infra ... explicitly classified as not
verdicts, not diff-related"). The merge closed one minute after the prior worker leg
(`ember-drifter-restricts`) reported its hand-off at APPROVED and ended its turn — the leg died
at its 18:36:55Z lease expiry without ever seeing the merge (the board's 18:37:05Z failure
record is that lease lapse — lifecycle, not a verdict), and this leg re-armed at 18:38:06Z on
the fresh claim (charter token == live token, criteria flags all MET, stage in_review holding).

**First-hand re-verify at the current main tip `2a692dbaa`** (6 other-lane commits sit between
the branch base `1b5b0ac9b` and the tip — 4 pre-merge: `2ee518883` #2373, `db039d230` #2372,
`893d8cb83` #2369, `952ed49c4` #2371; 2 post-merge: `fbbae1bef` #2374, `2a692dbaa` #2357; main
moved exactly 2 past `0f7c2d4bb` — zero deltas to this task's artifacts):

- **The fix artifacts are intact on the tip:** ci.yml `sdk-canary` services.postgres
  (`POSTGRES_USER: llmsafespaces` at :900, the role-pinned `--health-cmd "pg_isready -U
  llmsafespaces -d llmsafespaces"` at :924, `--health-start-period 30s` at :928) and the
  authenticated pre-flight step `Wait for postgres (authenticated health gate)` at :964, before
  `Run DB migrations`.
- **Both born-red pins PASS at the tip** (`TestSDKCanary_PostgresHealthGateAuthenticatesAsTheInitRole`,
  `TestSDKCanary_AuthenticatedPreFlightGatePrecedesMigrations`, `-count=1`).
- **The lane's fourth green run re-verified via API** (run `49706756927` @ `13092dc89`, job
  `153126669275` **success**, the `Wait for postgres (authenticated health gate)` step green in
  the job's step list). Every main push since `13092dc89` was docs/test-record traffic and no
  SDK lane has run since: the pushes `952ed49c4` and `0f7c2d4bb` had their CI runs
  concurrency-cancelled within seconds (no skip evidence observable there — the runs never
  reached a conclusion), while `fbbae1bef`'s completed run shows the SDK Integration job
  **SKIPPED-not-failed** (docs-only runs skip the SDK lanes) — so the four-green record stands
  unblemished: #2341 ×2 + #2358's head + merged main.
- **The CHANGELOG heading corruption is repaired on the tip**: 194 headings measured at
  `2a692dbaa` (the clean baseline this worklog has cited since the janitor commit) — the 773
  stack this leg recorded as "owned by the squashing lanes (#2370/#2373)" is gone; the shipped
  duplicate-heading guard is green at the tip's own posture.
- **Fleet context, not this lane's red:** the two latest completed main runs' single failure is
  `Test (full suite, race detector)` with `[setup failed]` on the `controller/...` packages —
  the verbatim cause is the Go module proxy (`proxy.golang.org ... stream error: stream ID 111;
  INTERNAL_ERROR` downloading `sigs.k8s.io/controller-runtime@v0.20.3`), a transient proxy
  outage, not code and not the SDK lane; every other package in those runs reports `ok`.

**Board state:** all four acceptance criteria MET, stage `in_review` since 17:51:53Z — the
criteria walk and the → done move belong to the wrap-up reviewer; the claim holder parks. This
leg's delta: this worklog section + the COORDINATE row's header/tail refresh. No code, no
ci.yml, no CHANGELOG.md edit.

