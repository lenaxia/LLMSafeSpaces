# Worklog: the B1 send/settle totality suite (tsk-modest-wolfhound-indicates)

The harness-behavior contract's B1 is the interface's FIRST contract —
every Send produces a settle or a typed failure, never silence (#2313
restated at behavior level) — and its coverage was partial at the SUITE
level: the #2314 pins cover the 429 retry, the #2319 family covers the
exactly-once, the breaker covers the parking — but no suite walked the
FULL failure taxonomy through the interface asserting totality. This
landing is that suite.

## What lands

1. **`tests/harness/sendsettle`** — the B1 suite (`HarnessSendSettleTotality`
   + `HarnessSendSettleSuccessPath`), ONE implementation parameterized by
   the harness handle (the REV-2 architecture rule: the assertions are
   written once and run across both in-tree harness legs; the legs differ
   only in the scripted double their handle constructs, which lives in the
   adapter packages — never a suite-local fake, per
   `tests/harness/README.md`'s construction note).

   - **The taxonomy** (the L1 closed enum + the born-red class, 11 rows):
     provider 429 capacity (the incident's verbatim
     `429 "No deployments available… Try again in 300 seconds"`), 429
     free-limit (quota — fail fast even when the graceful retry is ON),
     provider 5xx, mid-stream break, partial-stream death (content
     preserved + the typed marker), timeout, auth failure, unknown, and
     the empty-turn silence class (the 2026-12-13 shape — no verbatim
     exists; the ONE classifier repairs it into the canonical typed
     failure).
   - **The matrix**: 11 classes × 2 legs (pi, opencode) × 2 retry
     policies (graceful retry ON: the bounded 3-attempt policy with an
     injectable clock; OFF: the single-attempt shape) = 44 cells, each
     asserting: settle-or-typed (a `classifyOutcome` totality
     classifier: settled = Error nil + non-empty parts + the output
     riding; typed = the structured provider_error with the expected
     verbatim-or-canonical reason, exhaustion cells carrying
     verbatim-first + attempts-made via `agent.ExhaustedText`; SILENCE =
     the completed-empty turn — the B1 violation), the same-request
     evidence (every attempt re-issues the IDENTICAL prompt/body), the
     notice count, and the recorded waits (retry ON: the instructed
     300s wait then the identical re-issue lands as a normal completion,
     2×300s under exhaustion; quota fail-fasts with zero waits even when
     ON; retry OFF: one attempt, zero waits, typed).
   - **The totality invariant, exhaustive**: a ledger accumulates every
     cell's outcome and the closing assertion walks the full matrix —
     zero silence, no unmarked turn; a red names every silent cell.
   - **The success path**, named: both legs × both policies settle with
     the output (non-empty projectable parts carrying the scripted
     answer).

2. **The per-harness doubles, landed where the translation lives** —
   `pkg/agent/pi.ScriptedHarness` (a `Transport` over a scripted session
   dir: the .jsonl entries chained, the command envelopes, the per-run
   event script ending in `agent_settled`, the computed `get_entries`
   with the durable since-cursor semantics — the same shapes the
   in-package fixture transport carries, as an EXPORTED constructor) and
   `pkg/agent/opencode.ScriptedHarness` (the opencode 1.18.x V1 wire
   over an httptest server: the `/api/info` HTML catch-all that pins the
   V1 dialect, the auth gate, the message route scripted per attempt,
   plus an `Adapter()` constructor wiring the REAL resolution path).
   Both accept the SAME five-field `ScriptedTurn` vocabulary
   (Text/Verbatim/ZeroPart/Partial/PartialText); each translates it into
   its own wire — the adapters' domain. Both files ride the
   `//go:build integration` tag (the cross-package shared-harness
   convention — `pkg/agent/opencode/integration_harness.go` precedent),
   so no test scaffolding compiles into production builds.

3. **The tag-off lane skips loudly** — the suite package carries an
   untagged stub (`tagoff_skip_test.go`, `//go:build !integration`)
   whose single test skips NAMING the tag and the tagged run command:
   a build that excludes the doubles is a typed skip, never silent-green
   (the same loud-skip semantics the credential-absent lanes carry).

4. **The battery + the home** — `make harness-behavior-tier1`'s B1 leg
   gained the sendsettle line (`-tags integration`, `-timeout 600s`);
   `tests/harness/README.md` carries the suite row (the first LANDED
   row — the suite is mocked and deterministic, so it rides the tier-1
   per-PR battery rather than the tier-2/3 credential lanes).

## Assumptions (rule 7) and their validation

| # | Assumption | Validation |
|---|---|---|
| 1 | The adapters' Send paths translate every injected failure class into the typed contract (the in-package pins say so per-kind; the SUITE needed the end-to-end walk) | The 44-cell matrix runs green on the landed tree first-hand (`go test -tags integration ./tests/harness/sendsettle/`) |
| 2 | The retry loop's exhaustion annotation composes `ExhaustedText` in BOTH policies' typed outcomes (retry OFF exhausts after attempt 1 — `attempt >= max` fires immediately) | Traced through `pkg/agent/provider429.go` `SendWith429Retry` and asserted exactly (the off-arm 429-capacity reason IS the verbatim + `after 1 attempts`) |
| 3 | Quota 429s fail fast under BOTH policies (the classifier's `reQuota` verdict is non-retryable — the graceful retry must not engage) | The free-limit cells assert attempts=1 + zero waits + zero notices under retry ON |
| 4 | The pi ring/cursor path survives the scripted retry (attempt 2's historyPage delta chains from attempt 1's cursor) | The retry-lands cell passes — the linear-extension preconditions (cursor==leaf, chained delta, tail==leaf) hold on the scripted files |
| 5 | The `integration` build tag is the right gate for exported test doubles | `go test ./...` untagged skips all-gated directories silently (verified in a scratch module) — no CI breakage; the explicit-pattern lanes carry the tag; the stub makes the skip loud |
| 6 | The in-package pins keep passing alongside the new doubles (no name collisions, no behavior drift) | `go vet -tags integration` on both adapter packages + the full in-package suites re-run green (below) |

## Born-red (the acceptance criterion: the historically-silent class reddens)

The born-red leg is the `empty_turn_silence_born_red` row — the
2026-12-13 incident's shape (the provider answers with a clean record
and NO content; the pre-fix tree rendered completed-empty turns).
Verified by mutation A/B on a scratch worktree (never committed):

- **Mutation**: `pkg/session/turnfailure.go`'s `AttachTurnFailure` (the
  ONE zero-part classifier both adapters feed) reverted to `return m`.
- **Red arm**: `go test -tags integration ./tests/harness/sendsettle/`
  fails EXACTLY the four empty-turn cells (both legs × both policies):
  `suite_test.go:562: B1 VIOLATION — send produced SILENCE:
  completed-empty assistant turn (the 2026-12-13 silence shape)`.
- **Precision**: all 40 other cells stay green under the mutation (the
  error-marker shapes ride the adapters' own stopReason/error-object
  paths, not the zero-part repair) — the suite discriminates the
  silence class, it does not just fail everywhere.
- **Green arm**: the landed tree passes the full 48-cell run.

## Verification (first-hand, this head)

- `go test -tags integration -count=1 -timeout 300s ./tests/harness/sendsettle/`
  → `ok … 0.049s` — 44 matrix cells + 4 success-path arms, all PASS.
- `gofmt -l` clean on the three new files; `go vet -tags integration`
  clean on `./tests/harness/sendsettle/`, `./pkg/agent/pi/`,
  `./pkg/agent/opencode/`.
- The in-package suites unaffected: `go test ./pkg/agent/pi/
  ./pkg/agent/opencode/ ./pkg/session/` green (18.5s on the opencode
  leg).
- `make harness-behavior-tier1` end-to-end: green including the new B1
  sendsettle leg (`ok … 0.051s`).
- Untagged `go test ./tests/harness/sendsettle/` → the loud typed skip
  naming the tag (never an error, never silent-green).
- **Pre-existing, observed, NOT this landing's regression** (rule 5
  honesty): `go test -tags integration ./pkg/agent/opencode/` (whole
  package, no `OPENCODE_BINARY` env) hangs in the real-binary
  origin-plugin legs (`TestOriginPlugin_InjectsCallingSessionID`) and
  times out — verified pre-existing on a PRISTINE HEAD worktree (same
  timeout without any of this landing's files present). CI runs those
  legs env-gated and `-run`-scoped (ci.yml:774); the bare local whole-
  package tagged run was never a supported lane. Unchanged here; the
  tagged whole-package run is not part of any battery.

## Deliberately not done here

- The L2/L3 arms of B1's interface-level assertion (keyed admission
  exactly-once, the ladder's ledger, the wake attempt-lease) — the
  #2257/#2319 pin families own them at their seams; this suite owns the
  L1 totality walk the contract's tier-1 column lacked.
- The tier-2/3 lane wiring (the nightly workflow, the release gate) —
  the tier-lanes story's scope; this suite is deterministic and rides
  the tier-1 battery.

## Salvage-verification leg (successor session, the pushed head)

The lane reached the attempts cap holding this pushed state
(exhaustion-salvage: branch `test/send-settle-totality`, PR 2403, head
`a6c5b7a2f1da`). The successor session inherited — and verified
first-hand rather than restarted or re-derived:

- **The salvage pointer checked against reality**: local worktree HEAD
  == `a6c5b7a2f1da` == `origin/test/send-settle-totality` tip == PR
  2403's `headRefOid`; working tree clean; `origin/main` unmoved
  (`33fbbe09c` is an ancestor — no rebase needed).
- **The full matrix re-run on the landed head**: `go test -tags
  integration -count=1 ./tests/harness/sendsettle/` → all 44 totality
  cells + the 4 named success-path arms PASS (`ok … 0.045s`).
- **The born-red A/B REPRODUCED independently** (scratch worktree off
  the head, never committed, removed after): `session.AttachTurnFailure`
  mutated to the identity → EXACTLY the four
  `empty_turn_silence_born_red` cells FAIL with `B1 VIOLATION — send
  produced SILENCE: completed-empty assistant turn (the 2026-12-13
  silence shape)` and all 40 other cells stay green — byte-identical to
  this worklog's mutation-A record above; restore → green.
- **The gates re-run**: `make harness-behavior-tier1` end-to-end green
  including the sendsettle line (`ok … 0.049s`); `gofmt -l` clean;
  `go vet` clean tagged + untagged on the touched packages.
- **PR 2403 state at handoff**: OPEN, MERGEABLE, reviewDecision
  APPROVED, every status check SUCCESS (CI `Test (-short, with
  coverage)`, `Test (full suite, race detector)`, Lint, the security
  scans, the build matrix) on `a6c5b7a2f1da` — repo main is not
  protected, so the approval carries.
- **Acceptance criteria, evidenced on the pushed head** (the four
  board flags stay reviewer-walked — ruling 2026-10-27, no worker
  self-certification): (1) the taxonomy matrix, zero silence — the
  ledger assertion walks 11×2×2 cells, the A/B shows it discriminates;
  (2) the success path asserted — `TestHarnessSendSettleSuccessPath` +
  the `success_settles_with_output` rows; (3) the retry-policy
  interactions — every class × `retry_on`/`retry_off` with per-policy
  attempts/notices/waits/reason expectations; (4) both legs + born-red —
  the pi and opencode legs and the reproduced empty-turn red.

Handoff: the board row re-asserted at `in_review` with the PR as the
evidence artifact; never self-merge.

## Second salvage-verification leg (successor session t2, the pushed head `a18f53224`)

The row returned to `in_progress` after the attempts-cap deposition; the
token-claimed successor re-verified the inherited state first-hand
(the pointer treated as a starting point, never as verified truth):

- **The pointer checked against reality**: worktree HEAD ==
  `origin/test/send-settle-totality` tip == PR 2403's `headRefOid`
  (`a18f53224` — the suite commit `a6c5b7a2f` plus the two docs-only
  worklog legs); working tree clean; `origin/main` unmoved
  (`33fbbe09c`) — no rebase needed.
- **The full matrix re-run**: 44 totality cells + the 4 named
  success-path arms PASS on the pushed head (50 `--- PASS` lines with
  `-v`, zero failures).
- **The born-red A/B REPRODUCED again** (fresh scratch worktree off
  the head, never committed, removed after): the same
  `AttachTurnFailure`-to-identity mutation → EXACTLY the four
  `empty_turn_silence_born_red` cells FAIL with the same
  `B1 VIOLATION — send produced SILENCE` text, all 40 other cells
  green; restore → green. The suite's discrimination of the silence
  class is stable across independent reproductions.
- **`make harness-behavior-tier1` re-run end-to-end**: every family
  green including the B1 sendsettle leg.
- **CI delta on the pushed head**: the original run on the suite code
  (50025629598, 09:55) is ALL SUCCESS; the re-run triggered by the two
  docs-only worklog legs (50121046594, 18:02) COMPLETED `success` with
  exactly one failed job — `SDK Integration (live API canaries)` —
  which the workflow declares `continue-on-error: true` (non-blocking
  by design, "non-blocking while the workspace-creating scenarios are
  being fixed"), and which PASSED on byte-identical code in the 09:55
  run: a flake in the known-flaky non-blocking lane, not a regression.
  Every blocking check green on both runs.

Handoff: the board row moved to `in_review` with the PR as the
evidence artifact; never self-merge.

## Third salvage-verification leg (successor session t3, the pushed head `d250089d9`)

The row returned to `in_progress` once more; the token-claimed successor
re-verified the inherited state first-hand (the pointer as the starting
point, never as verified truth):

- **The pointer checked against reality**: worktree HEAD ==
  `origin/test/send-settle-totality` tip == PR 2403's `headRefOid`
  (`d250089d9` — the suite commit `a6c5b7a2f` plus the three docs-only
  worklog legs); working tree clean; `origin/main` unmoved
  (`33fbbe09c`) — no rebase needed.
- **The full matrix re-run on the pushed head**: `go test -tags
  integration -count=1 ./tests/harness/sendsettle/` → the 44 totality
  cells + the 4 named success-path arms all PASS (`ok … 0.050s`).
- **The born-red A/B REPRODUCED a third time** (fresh scratch worktree
  at the suite commit, never committed, removed after): the
  `AttachTurnFailure`-to-identity mutation → EXACTLY 4 FAIL — the four
  `empty_turn_silence_born_red` cells (both legs × both policies), each
  with `B1 VIOLATION — send produced SILENCE: completed-empty assistant
  turn (the 2026-12-13 silence shape)` — and EXACTLY 44 PASS (the 40
  other matrix cells + the 4 success arms stay green under the
  mutation): the suite still DISCRIMINATES the silence class, three
  independent reproductions, byte-identical red set each time.
- **The gates re-run**: `make harness-behavior-tier1` end-to-end green
  including the B1 sendsettle line (`ok … 0.047s`); `gofmt -l` clean;
  `go vet -tags integration` clean on the sendsettle suite and both
  adapter packages.
- **PR 2403 state at handoff**: OPEN, MERGEABLE, reviewDecision
  APPROVED (three approving reviews), `headRefOid d250089d9`. The
  substantive CI on the suite-code commit `a6c5b7a2f` (run 50025629598)
  is `success` first-hand. The CI run triggered by the latest docs-only
  push (50127373526 on `d250089d9`) is `cancelled` — the docs-only
  detection gate's fast-path shape on a `*.md`-only delta, no code on
  the run; the PR Review workflow re-run on the same push (50127374240)
  COMPLETED `success` and the review decision stayed APPROVED.

Handoff: the board row moved to `in_review` with the PR as the
evidence artifact; never self-merge.

## Fourth salvage-verification leg (successor session t4, the pushed head `28bfe3abcd8d`)

The row returned to `in_progress` under a fresh salvage claim; the
token-claimed successor re-verified the inherited state first-hand
(the pointer as the starting point, never as verified truth):

- **The pointer checked against reality**: worktree HEAD ==
  `origin/test/send-settle-totality` tip == PR 2403's `headRefOid`
  (`28bfe3abcd8d` — the suite commit `a6c5b7a2f` plus the three
  docs-only worklog legs); working tree clean; `origin/main` unmoved
  (`33fbbe09c`) — no rebase needed.
- **The carried-open advisory finding FIXED in this commit**: the
  reviews at `a18f53224`, `d250089d9`, and `28bfe3abcd8d` all carried
  one open `style` item (`worklog-dup-verify-bullet`) — the untagged
  loud-skip verification bullet appeared twice (lines 122-123 and
  133-134). This docs-only commit deletes the duplicate — the
  ledger's stated fix cost, applied; no code change, no waiver
  needed.
- **The full matrix re-run first-hand on the pushed head**:
  `go test -tags integration -count=1 ./tests/harness/sendsettle/` →
  the 44 totality cells + the 4 named success-path arms all PASS
  (`ok … 0.050s`); the untagged lane emits the loud typed skip
  (`ok … 0.003s`); `gofmt -l` clean; `go vet -tags integration` clean
  on the sendsettle suite and both adapter packages.
- **The born-red A/B REPRODUCED a fourth time** (fresh scratch
  worktree off the head, never committed, removed after): the
  `AttachTurnFailure`-to-identity mutation → EXACTLY 4 subtest FAIL —
  the four `empty_turn_silence_born_red` cells (both legs × both
  policies), each with `B1 VIOLATION — send produced SILENCE:
  completed-empty assistant turn (the 2026-12-13 silence shape)` —
  plus the parent ledger assertion's FAIL (the closing zero-silence
  check accounting for the four red cells — expected). ZERO other
  cells redden: the suite still DISCRIMINATES the silence class,
  four independent reproductions, byte-identical red set each time.
- **The canary non-blocking declaration re-confirmed first-hand**:
  the sole non-SUCCESS job on the head's CI rollup is
  `SDK Integration (live API canaries)` (run 50129928615, failed
  19:07:28); `.github/workflows/ci.yml:884` declares the job
  `continue-on-error: true` ("non-blocking while the
  workspace-creating scenarios are being fixed ... flip to false so
  the canary gates merges") — the known-flaky, explicitly
  non-gating lane. Every blocking check SUCCESS.
- **PR 2403 state at leg start**: OPEN, MERGEABLE, reviewDecision
  APPROVED with FOUR approving reviews — the latest submitted at the
  exact pushed head `28bfe3abcd8d`. This leg's docs-only push will
  re-trigger the PR Review workflow; the code files stay byte-
  identical to that reviewed head.

Handoff: the board row moved to `in_review` with the PR as the
evidence artifact; never self-merge.

## Fifth salvage-verification leg (successor session t5, the pushed head `a1c792f1e`)

The row returned to `in_progress` under the exhaustion-salvage claim;
the token-claimed successor re-verified the inherited state first-hand
(the pointer as the starting point, never as verified truth):

- **The pointer checked against reality**: worktree HEAD ==
  `origin/test/send-settle-totality` tip == PR 2403's `headRefOid`
  (`a1c792f1e` — the suite commit `a6c5b7a2f` plus the four docs-only
  worklog legs); working tree clean; `origin/main` unmoved
  (`33fbbe09c`) — no rebase needed.
- **The full matrix re-run first-hand on the pushed head**:
  `go test -tags integration -count=1 -timeout 300s -v
  ./tests/harness/sendsettle/` → 50 `--- PASS` lines (the 44 totality
  cells + the 4 named success-path arms + the two parents), ZERO
  `--- FAIL` (`ok … 0.049s`); the untagged lane emits the loud typed
  skip naming the tag.
- **The born-red A/B REPRODUCED a fifth time** (fresh scratch
  worktree off the head, never committed, removed after): the
  `AttachTurnFailure`-to-identity mutation → EXACTLY 4 subtest FAIL —
  the four `empty_turn_silence_born_red` cells (both legs × both
  policies) — plus the parent ledger assertion's FAIL (the closing
  zero-silence check accounting for the four red cells), each with
  `suite_test.go:562: B1 VIOLATION — send produced SILENCE:
  completed-empty assistant turn (the 2026-12-13 silence shape)`;
  44 subtests stay green (the 40 other matrix cells + the 4 success
  arms — the success path correctly never rides the zero-part
  repair): five independent reproductions, byte-identical red set
  each time.
- **The gates re-run**: `make harness-behavior-tier1` end-to-end green
  including the B1 sendsettle line (`ok … 0.047s`); `gofmt -l` clean
  on the new files; `go vet -tags integration` clean on the sendsettle
  suite and both adapter packages.
- **PR 2403 CI completed on the exact pushed head `a1c792f1e`**: the
  rollup (run 50150357239/50150357225/50150357820) finished with
  EVERY blocking check SUCCESS first-hand — `Test (-short, with
  coverage)` pass (19m11s), `Test (full suite, race detector)` pass
  (16m30s), `review / review` pass, Lint, govulncheck, Trivy, Gitleaks,
  the Board suite, the Harness ABI freeze gate, the Origin plugin pin,
  both Frontend builds — and reviewDecision APPROVED (FIVE approving
  reviews). Two non-SUCCESS jobs, neither blocking:
  `SDK Integration (live API canaries)` (fail, 1m46s) — the job
  `.github/workflows/ci.yml:884` declares `continue-on-error: true`
  (non-blocking while the workspace-creating scenarios are being
  fixed), the known-flaky non-gating lane that PASSED on
  byte-identical code in the suite-commit run (50025629598); and
  `Coverage delta (vs merge-base)` (`cancelled`) — the informational
  coverage job ("Nothing needs this job" per its ci.yml comment),
  caught by the supersede cancellation when the NEXT head's push
  landed: a cancellation artifact of the docs-only relay, not a
  check result. The run-level conclusion reads `cancelled` for the
  same supersede reason; every BLOCKING check inside it is
  `success`.

Handoff: the board row moved to `in_review` with the PR as the
evidence artifact; never self-merge.

## Sixth salvage-verification leg (successor session t6, head `d6d1062be`)

The sixth review (submitted at the fifth leg's head `d6d1062be`,
21:02:50, verdict APPROVED) carried one `docs-truth` finding against
the fifth leg's CI bullet above — the word "sole": run 50150357239
had TWO non-SUCCESS jobs, the non-gating canary failure AND the
informational `Coverage delta (vs merge-base)` job caught `cancelled`
by the supersede cancellation. This commit applies the reviewer's
stated fix verbatim (the bullet now names both jobs and the run-level
`cancelled` supersede artifact); code files stay byte-identical to
the reviewed head. PR 2403 at leg start: OPEN, MERGEABLE, SIX
reviews, the latest APPROVED at `d6d1062be` exactly.

Board-row reality (recorded for the next reader): the row deposed at
20:43:26 while leg 4 held it (the attempts cap reached mid-watch —
CI observation on `a1c792f1e` — with the lease not yet at its
recorded expiry), landed in `backlog` with a cooldown that rolled
forward an hour on expiry (now 22:15:26Z, attempts reset to 0 by the
fresh-judgment ledger). The worker-grade in_review flip needs a
fresh charter claim (a claimed row's forward write); a claimless
backlog→in_review/in_progress move is refused by the stage machine
("not enumerated") — by design, backlog rows are re-dispatch
candidates, not review rows. The lane's artifact — PR 2403, APPROVED
at its head with zero open findings once this correction lands — is
complete regardless of the row's stage; the orchestrator's
re-dispatch performs the bookkeeping flip. Never self-merge.

## Seventh salvage-verification leg (successor session t7, head `485fb808f`)

The row returned to `in_progress` under a fresh charter claim (the
claim token the sixth leg recorded as the missing piece for the
worker-grade flip); the token-claimed successor re-verified the
inherited state first-hand (the pointer as the starting point, never
as verified truth):

- **The pointer checked against reality**: worktree HEAD ==
  `origin/test/send-settle-totality` tip == PR 2403's `headRefOid`
  (`485fb808f` — the suite commit `a6c5b7a2f` plus the five docs-only
  worklog legs); working tree clean; `origin/main` unmoved
  (`33fbbe09c` is an ancestor) — no rebase needed.
- **The full matrix re-run first-hand on the pushed head**:
  `go test -tags integration -count=1 -timeout 300s -v
  ./tests/harness/sendsettle/` → 50 `--- PASS` lines (the 44 totality
  cells + the 4 named success-path arms + the two parents), ZERO
  `--- FAIL` (`ok … 0.114s`); the untagged lane emits the loud typed
  skip naming the tag (`ok … 0.003s`).
- **The born-red A/B REPRODUCED a seventh time** (fresh scratch
  worktree at the head, never committed, removed after): the
  `AttachTurnFailure`-to-identity mutation → EXACTLY 4 subtest FAIL —
  the four `empty_turn_silence_born_red` cells (both legs × both
  policies), each with `suite_test.go:562: B1 VIOLATION — send
  produced SILENCE: completed-empty assistant turn (the 2026-12-13
  silence shape)` — plus the parent ledger assertion's FAIL (the
  closing zero-silence check accounting for the four red cells, the
  leg-4-recorded shape); ZERO other subtests redden: the suite still
  DISCRIMINATES the silence class, seven independent reproductions,
  byte-identical red set each time.
- **The gates re-run**: `make harness-behavior-tier1` end-to-end
  green including the B1 sendsettle line (`ok … 0.107s`); `gofmt -l`
  clean on the four suite/double files; `go vet -tags integration`
  clean on the sendsettle suite and both adapter packages.
- **PR 2403 state at this leg**: OPEN, MERGEABLE, reviewDecision
  APPROVED with SEVEN approving reviews — the latest submitted at the
  exact pushed head `485fb808f` (21:25:32Z); the PR Review workflow
  run on `485fb808f` COMPLETED `success`. CI run 50160004344 on the
  same head: every blocking check observed `pass` at leg time (Test
  -short with coverage, Test full suite race detector, Lint,
  govulncheck, Trivy, Gitleaks, the Board suite, the Harness ABI
  freeze gate, the Origin plugin pin, SDK Contract Tests, and the
  build matrix incl. both controller arms except the queued amd64
  build) with three jobs still pending at push time —
  `Build Controller (linux/amd64)` (queued), `Coverage delta (vs
  merge-base)` (informational, the supersede-catch shape), and
  `SDK Integration (live API canaries)` (the ci.yml:884
  continue-on-error non-gating lane). The code files are byte-
  identical to the seven-times-reviewed head; this leg's push is
  docs-only (this worklog section).
- **The flip attempted and REFUSED — the deposition struck mid-leg**:
  the row was deposed at 22:41:56Z (the attempts cap — this leg's
  charter claim was attempt #3; the recorded lease still had ~40 min
  to run) while the leg was mid-verification, before this leg's
  docs-only push landed; the worker-grade in_progress→in_review move
  therefore returned 409 `stage_transition` (`backlog→in_review is
  not enumerated in the machine`), and the post-cooldown (23:13:56Z)
  manager-grade re-claim attempt (backlog→in_progress, claimless)
  returned the same guard — a backlog row is a re-dispatch candidate,
  exactly the sixth leg's recorded mechanics. The cooldown rolled
  forward an hour on expiry (now 2026-12-18T00:13:56Z) with attempts
  reset to 0 by the fresh-judgment ledger. The seventh leg's earlier
  draft recorded the flip as performed; this bullet replaces that
  claim with the refusal record — the leg's other bullets (all
  first-hand run results) stand unchanged.
- **The eighth review (22:48:49Z, at this leg's pushed head
  `853eca6c2`) posted APPROVED with zero findings** ("Nothing open
  remains"), verifying the leg's claims first-hand and confirming the
  superseded run 50160004344's blocking checks completed `success`
  (incl. the queued `Build Controller (linux/amd64)`) before the
  supersede cancellation caught only the informational
  `Coverage delta` and the non-gating canary jobs.

Handoff: PR 2403 APPROVED at `853eca6c2` (eight approving reviews,
zero open findings); the board row sits in `backlog` (cooling until
2026-12-18T00:13:56Z, attempts reset) awaiting the orchestrator's
re-dispatch — the re-dispatch performs the bookkeeping in_review flip
(the sixth leg's recorded gap, unresolvable from a worker session by
design); the adjudication packet is delivered to the orchestrator
session; never self-merge.

## Ninth salvage-verification leg (the fresh charter claim, the MERGED head `016706ce1`)

The orchestrator's post-merge pointer (2026-12-17) re-dispatched the
lane: PR 2403 is MERGED, the suite is LANDED, and the remaining work
is the charter-match verification of the merge itself plus the
bookkeeping flip. The row returned to `in_progress` under this leg's
fresh charter claim (attempt #1 post-reset; the 00:13:56Z cooldown
passed; the eighth leg's docs-truth correction stands as recorded).
The verification ran against the MERGED tree (`origin/main` tip
`016706ce1`, detached scratch worktree) AND the topic-branch worktree
clean at `8896f973e` == `origin/test/send-settle-totality`:

- **The merge verified element-by-element against the charter**:
  (1) the suite file `tests/harness/sendsettle/suite_test.go` — the
  full taxonomy, 11 entries (the success settle + 429 capacity ×2
  shapes + 429 free-limit + 5xx + mid-stream break + partial-stream
  death + timeout + auth + unknown + the born-red empty-turn class)
  × 2 legs × 2 retry policies = 44 cells, the zero-silence ledger
  closing the matrix, the verbatim reason anchors byte-identical to
  the in-tree pins; (2) the scripted doubles landed in the adapters
  where the translation lives — `pkg/agent/pi/scriptedharness.go` (535
  lines) + `pkg/agent/opencode/scriptedharness.go` (233 lines), the
  SAME five-field `ScriptedTurn` vocabulary, `//go:build integration`;
  (3) the loud-skip pin `tagoff_skip_test.go` (`//go:build
  !integration`, the skip names the tag + the run command); (4) the
  tier-1 leg — `make harness-behavior-tier1` gained the sendsettle
  line (Makefile, run with `-tags integration`); `tests/harness/
  README.md` carries the suite row; CHANGELOG [Unreleased] carries
  the entry; the worklog landed renumbered as `1436_`.
- **The matrix green first-hand on both trees**: the worktree
  (`-v`) → 50 `--- PASS` lines (44 totality cells + 4 success-path
  arms + the two parents), ZERO silence; the merged head (non-verbose)
  → `ok 0.047s`.
- **The born-red A/B REPRODUCED an eighth time** (fresh scratch
  worktree detached at `016706ce1`, never committed, removed after):
  `session.AttachTurnFailure` → identity mutation → EXACTLY 4 FAIL —
  the four empty-turn cells (pi/opencode × retry_on/retry_off), each
  `B1 VIOLATION — send produced SILENCE: completed-empty assistant
  turn (the 2026-12-13 silence shape)` — byte-identical red set to the
  seven prior reproductions; all 40 other matrix cells + the success
  path stay green; restore → `ok 0.047s` green.
- **The loud-skip lane verified live**: the untagged run of the suite
  package → `SKIP: TestSendSettleTagOffLoudSkip` naming the tag and
  the `-tags integration` run command (never silent-green).
- **`make harness-behavior-tier1` green end-to-end** (45s wall) on the
  worktree incl. the B1 sendsettle leg and every other pin family —
  the suite rides the named per-PR gate as chartered.
- **The board bookkeeping performed under the live claim**: the four
  acceptance criteria recorded met (first-hand evidence above), the
  worker-grade in_progress→in_review flip with
  evidenceUrl=https://github.com/lenaxia/llmsafespaces/pull/2403 (the
  sixth leg's recorded gap closed by the re-dispatch — the prior
  refusal was the deposed backlog row, not the move itself). The
  wrap-up/done moves stay the reviewer's; never self-merge (moot —
  merged).

Handoff: the lane's deliverable is MERGED and verified against its
charter end to end (ninth leg, first-hand); the board row sits in
`in_review` with the evidence URL awaiting the reviewer's done move.

## Tenth salvage-verification leg (the fresh charter claim 2026-12-19, the verification reproduced)

The row was deposed again after the ninth leg (the 2026-12-19T10:24Z
failure, criteria reverted unmet, stage back to `in_progress`); the
orchestrator's standing pointer re-dispatched the same remaining work
(VERIFY the merge against the charter, then the bookkeeping under the
live claim). This leg inherited the pushed state (branch tip
`6a78e708e` — docs-only past the merge, the suite code byte-identical
to `016706ce1`) and re-verified first-hand in the re-created worktree
`/workspace/wt-send-settle`:

- **The matrix green first-hand**: `go test -tags integration -v
  ./tests/harness/sendsettle/` → 44 totality cell PASSes (11 classes ×
  2 legs × 2 retry policies) + the 4 success-path arms + both parents,
  ZERO FAIL; the ledger's closing walk confirms every leg × class ×
  policy cell resolved (`len(ledger) == legs × taxonomy × 2`).
- **The loud-skip lane live**: the untagged verbose run → `--- SKIP:
  TestSendSettleTagOffLoudSkip` naming the tag and the `-tags
  integration` run command.
- **The born-red A/B REPRODUCED a ninth time** (scratch worktree
  detached at `016706ce1`, mutation never committed, reverted after):
  `session.AttachTurnFailure` → identity → EXACTLY 4 FAIL, the four
  empty-turn cells (pi/opencode × retry_on/retry_off), each `B1
  VIOLATION — send produced SILENCE: completed-empty assistant turn
  (the 2026-12-13 silence shape)`, the ledger red `B1 totality
  violated on 4/44 matrix cells — SILENCE:` naming every silent cell;
  all 40 other cells + the success path stay green (the suite
  DISCRIMINATES the silence class); restore → ok (0.054s) green.
- **The tier-1 gate green end-to-end**: `make harness-behavior-tier1`
  incl. the B1 sendsettle leg (`ok 0.053s`) and every other pin
  family.
- **The charter elements confirmed at the merged tree**: the suite
  file `tests/harness/sendsettle/suite_test.go` (the taxonomy + the
  zero-silence ledger + the verbatim anchors byte-identical to the
  in-tree pins), the scripted doubles `pkg/agent/pi/scriptedharness.go`
  + `pkg/agent/opencode/scriptedharness.go` (integration-tagged, the
  shared five-field `ScriptedTurn` vocabulary), the loud-skip pin
  `tagoff_skip_test.go`, the tier-1 Makefile line, the README row, the
  CHANGELOG [Unreleased] entry, the COORDINATE row.

Handoff: the bookkeeping re-performed under the tenth leg's live
charter claim — the four criteria recorded met, the in_review flip
with evidenceUrl=https://github.com/lenaxia/llmsafespaces/pull/2403,
the wrap-up verdict approve per the re-dispatch pointer's
"wrap-up verdict → done". Never self-merge (moot — merged).

