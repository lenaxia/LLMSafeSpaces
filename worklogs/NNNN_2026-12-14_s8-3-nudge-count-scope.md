# Worklog: The S8-3 'nudged-but-undecided' timing flake — the pin counted nudges DB-wide while its episode nudges exactly one task; every fakeNudger count assertion audited and scoped to its task

**Date:** 2026-12-14
**Session:** tsk-sappy-council-endures (board: platform-defects-1213, epic: live-observed platform defects 2026-12-13)
**Status:** Fix implemented + locally verified (A/B lever proof); PR opened for the ≥3-consecutive-greens CI evidence

---

## Objective

Make `TestPin_S8_3_LiveClaimNeverAborted/"nudged-but-undecided"` stop being timing-flaky: scope its (and every sibling's) `fakeNudger` count assertion to the subtest's own seeded task, permanently encode the documented repro lever in the pin, and audit ALL other `fakeNudger` consumers with DB-wide count assertions (scope or record why each is safe).

## Provenance (the traceability record)

- **Failing run:** Secrets Integration **49248286005** @ main **78f9a8217** (2026-12-14 08:52Z), job 151511803024, step "Run -tags=integration kill-tests for pkg/board": `reclaim_abort_pins_test.go:333` — `Not equal: expected: 1, actual: 2`.
- **Green run an hour earlier:** **49245579064** @ **0ce710c04** (08:35Z). The two commits differ ONLY by CHANGELOG/chart/repolint commits (`cc11c0cc8` chart appVersion, `50ac2b90d` repolint worklog numbers, `78f9a8217` CHANGELOG de-dupe) — **byte-identical Go code**. Same code, different outcome ⇒ timing flake, not a regression.
- **The lane's two earlier independent red classes in the same window** (recorded so the lane's failure history stays one document — both NOT this flake):
  - 04:04Z–06:08Z reds (runs 49209738333, 49210219944, 49212111107, 49219275662, 49224711271): `TestSubscriptions_ConsultResolvesEpicEdgesForTaskEvents` — the #2311 (f9a299bd1, hierarchical fan-out) **born-red consult pin**, fixed by **e33620b6d**.
  - 08:03Z/08:07Z reds (runs 49240557732, 49241116397): `[build failed] api/internal/app/app.go:2050:13: no new variables on left side of :=` — the #2328 (0bd95e7fd) **merge residue**, fixed by **822112fc8**.
  - 08:52Z red (49248286005): THIS flake (S8-3 nudge count).
- **The one-delivery-call-site citation:** the reconciler delivers ladder nudges from exactly ONE call site — `deliverLadderNudges` (**reconciler.go:2907**), fed by the sweep's victim scan `rc1Reclaims` (**reconciler.go:560-595**) whose SQL selects EVERY `stage='in_progress'` row with `lease_expires_at IS NULL OR lease_expires_at < now()` in the DATABASE (no task filter). Every delivery lands in whatever `NudgeSender` is wired — in tests, the suite-wide `fakeNudger` (`lease_pins_test.go:95`). The production code is correct (one sweep, one stamp-guarded nudge per victim); the PIN's assertion was not scoped to its own task.

## Root cause (mechanism, code-verified)

1. `fakeNudger.Send` records EVERY nudge the reconciler delivers; `count()` is `len(f.sent)` — **DB-wide**.
2. The BoardSuite truncates board tables in `SetupTest`/`TearDownSuite` (**per TEST method**, harness_test.go:291/376) — testify does NOT re-run `SetupTest` between `s.Run` **subtests**, so rows persist across subtests within one method.
3. The suite's lease universe is real wall-clock (`LeaseDuration: 200ms`, `NudgeMeasureWindow: 200ms`, harness_test.go:271-279): every renewal/heartbeat/nudge-measure arm stamps `lease_expires_at = now()+interval`. By the time a later subtest sweeps, an earlier subtest's renewed row has lapsed again → it becomes a SECOND victim of the very sweep the pin faults.
4. `fakeLiveness.ObserveAssignees` (lease_pins_test.go:57-66) answers **unscripted** sessions with the quiet default `{Observed: true, Exists: true}` — the nudge-able shape. So the leftover row IS nudged → `count()==2` where the episode nudged 1.
   - Why the CI failure showed only the count red, not the `aborter.count()` assertion: the wedge verdict requires `NudgeMarkKnown: true` evidence (the scripted S8-2 shape); unscripted leftovers never carry it — they take another nudge arm, never an abort.

In the 08:52Z CI red the second victim was `s8-moving` (S8-3 subtest 1's row: renewed by movement, never nudged, `nudge_id` NULL → nudge-eligible at subtest 3's sweep).

## The fix

- **`fakeNudger.countFor(taskID)` / `sentFor(taskID)`** (lease_pins_test.go): task-scoped views of the delivery ledger, with the mechanism documented at the helper. `count()` stays (its remaining consumers are documented below), nothing in production changes.
- **All 4 `nudger.count()` sites in reclaim_abort_pins_test.go scoped** (S8-1 :157 zero-nudge, S8-2 :227, S8-3 heartbeat :299, S8-3 nudged :333) + S8-13 :1031 for uniformity.
- **All lease_pins_test.go pins scoped** (Lease2 counts + the `sentPayload(0)` block → `sentFor(task.ID)[0]`; Lease3/4/5/9/10/12, LeaseLadder_Flagged/ReclaimClearsEpisodeSlots) — 14 assertions.
- **`TestPin_V3_FlagOff_TodaysGraphVerbatim` scoped** (ladder_v3_pins_test.go): its second claimed row (`flag-off-parity-2`) genuinely coexists at the asserted sweep (a 2s-lease wall-clock window — thin but real).
- **The repro lever, encoded permanently in the S8-3 nudged subtest:** a deliberately-left EXPIRED in_progress row in a foreign workspace (seeded + claimed + `expireLease`) rides every future run of the pin. The pin now asserts `countFor(task.ID)==1` AND `countFor(leftover.ID)==1` — the leftover IS nudged (the DB-wide scan is real), and the pin counts its own task, not the database.

## The audit (every fakeNudger consumer with a DB-wide count assertion)

Method = testify suite method; `SetupTest` truncates before each method, so leakage can only come from rows the SAME method leaves behind (subtests or multi-row seeds) that are `in_progress` AND lease-lapsed AND quiet-default at the asserted sweep. Leftover rows in other stages (`failed` wedge verdicts, `backlog` re-pools) are not in the victim scan.

**Scoped (exposed or named by the charter):**

| Site | Why scoped |
|---|---|
| reclaim_abort S8-3 :333 (nudged) | THE CI red (run 49248286005). Subtest 1 leaves `s8-moving` renewed in wall-clock time; subtest 3's sweep lapses it → nudged → count 2. |
| reclaim_abort S8-3 :299 (heartbeat) | Same method: subtest 1's leftover lapses into subtest 2's sweeps. |
| reclaim_abort S8-2 :227 | Charter-named sibling; single-task today, scoped for uniformity (kills the class in the file). |
| reclaim_abort S8-1 :157, S8-13 :1031 | Charter-named file; zero-count sites scoped for uniformity. |
| lease Lease4 :407/:422 | Subtest 1 ("reaction/movement") leaves its row in_progress renewed + nudge slot cleared; subtest 2's sweep lapses it → quiet default → nudged. |
| lease Lease9 :632/:647/:666/:690 | Subtest 1 leaves `hb-floor` renewed (heartbeat response, slot cleared); subtest 2's sweeps re-nudge it → the `==1` and `==2` asserts break on a loaded runner. |
| lease Lease12 :804/:828/:847/:874/:913/:965 | Subtest 1 ends in_progress (busy belt renewal); subs 2-4 sweep over it. Subtest 4's `==0` would break too. |
| lease Lease2 :276/:299 + sentPayload block, Lease3 :333, Lease5 :453, Lease10 :758, LeaseLadder_Flagged :1067, ReclaimClears :1165/:1197 | Structurally single-task today, but in the charter-named helper file — scoped for uniformity. |
| ladder_v3 FlagOff :844 | Second row (`flag-off-parity-2`) coexists at the sweep with a real 2s wall-clock lease — thin exposure, scoped. |

**Documented safe (worklog-recorded reasons):**

| Site | Why already safe |
|---|---|
| heartbeat_lapse 2043B :149-151 (s.Run shapes) | Every subtest's row ends `StageFailed` (wedge verdict) — `failed` rows are outside the victim scan (`WHERE t.stage='in_progress'`), so no leftover can be a later subtest's second victim. |
| ladder_paused 2100R3 PauseScopeIsEffective :180 (s.Run kinds) | Each subtest's row ends `StageBacklog` (paused rows re-pool) — not a victim stage. |
| ladder_v3 OA3 :205/:213 (s.Run shapes) | Rows end `StageFailed` (wedge verdict) — outside the scan. |
| busy_ttl RenewalBudgetChain :246 | Single task in the DB at the asserted sweep; the second seed (`stuck-busy-past-lease`, :266) lands AFTER the assertion. |
| wait_freeze 2203B :173 | The wait-frozen row is the only in_progress row at the asserted sweeps; the control task (:189) is seeded after the assertion. |
| All remaining single-task methods (due_mark_2065 A/G, due_mark_2128 A-E, evidence_core ×3, 2043A/C/D/F, 2044E, 2100R3a/b + R4a/b, ladder_v3_lane3 ×2, ladder_v3 OA1/1b/2/4, ladder_v3 Rows ×14, settle_2042 A/B/C, stillborn) | Exactly one seeded/claimed in_progress row exists at every sweep in the method (fresh per-method truncate); the DB-wide count IS the task's count. Adjacent DB-wide `s.countEvents(...)` event-count asserts in these methods are safe by the same argument. |

## Verification

Local, at the fix head (PG 16.4 via the CI's `TEST_DATABASE_URL` contract, migrations applied in CI order):

- `go vet -tags=integration ./pkg/board/` — green; `gofmt -l pkg/board/` — clean.
- `go test -tags=integration -run 'TestBoardSuite/TestPin_S8_3_LiveClaimNeverAborted' -v` — 3/3 subtests PASS **with the encoded leftover row present**.
- **A/B lever proof (the documented repro lever, demonstrated):** flipping ONLY the two scoped assertions back to DB-wide `count()` under the encoded leftover row reproduces the EXACT CI signature — `Not equal: expected: 1, actual: 2` — then restoring `countFor` turns it green again. The lever is real, the scope is the minimal honest fix.
- Full suite, CI parity (`go test -timeout 300s -race -tags=integration -count=1 ./pkg/board/...`): **green 2/2 consecutive runs** (143.6s, 167.1s) — every run now exercises the leftover shape via the encoded lever.
- All previously-scoped pins re-run individually (S8-1..14, Lease1-12 + LeaseLadder, V3_FlagOff, Stillborn): green.

CI evidence (**3 consecutive post-fix Secrets Integration greens**, all at this PR's fix head f3b1fa9c3, each with the "Run -tags=integration kill-tests for pkg/board" step green — the workflow's changes-gate means a docs-only addendum skips the suite, so these three certify the fix code):

1. **49290027040** (pull_request, 2026-12-14T12:49:32Z, 8m1s): https://github.com/lenaxia/LLMSafeSpaces/actions/runs/49290027040 — job "pkg/secrets integration (Postgres + Redis)" success 7m44s.
2. **49297234773** (workflow_dispatch on the branch — the documented #1844 lever, 2026-12-14T13:28:02Z, 7m21s): https://github.com/lenaxia/LLMSafeSpaces/actions/runs/49297234773 — kill-tests step success (verified via job steps API).
3. **49299211246** (workflow_dispatch on the branch, 2026-12-14 ~13:41Z): https://github.com/lenaxia/LLMSafeSpaces/actions/runs/49299211246 — kill-tests step success (verified via job steps API).

## Addendum: the CI-lane closure (2026-12-14, same session, post-push triage)

- **The 4th consecutive Secrets Integration green** landed at the docs-only worklog head **84b753f81**: run **49300801067**, job **151692500533**, "pkg/secrets integration (Postgres + Redis)" **success 7m47s** (~13:57Z) — the gate ran the kill-tests step at this head too, so the greens now span both the fix head and the docs head.
- **The fix head's CI run (49290026972 @ f3b1fa9c3, 12:49Z) was red in Lint** — missed in the earlier evidence pass, caught by this session's re-triage of the push's FULL run list: `pkg/board/lease_pins_test.go:342:22: func (*fakeNudger).sentPayload is unused` (golangci-lint `unused`). The scoping commit re-pointed every `sentPayload(0)` call site to `sentFor(task.ID)[0]` and left the helper dead — `go vet` cannot see unused methods; golangci-lint can. **Fixed by deletion** (pure dead-code removal; the stale `sentPayload(0)` comment re-pointed to the `sentFor` shape) — vet + gofmt clean, behavior identical by construction. Class-lesson: the evidence pass must read EVERY lane of the push's run list, not only the workflow under triage (same lesson the lane's #2328 residue red taught).
- **The other two reds at the same push are NOT this PR's content** (classification recorded so the lane history stays one document):
  - **SDK Integration (live API canaries) 49290026946-sibling run, job canary step:** `FAIL tools/list: no error: EOF reading response` — the MCP stdio-scanner defect under active fix by tsk-wayward-whistle-sweeps (edc0da352 raises the scanner cap and stops mislabeling ErrTooLong as EOF). This PR touches only pkg/board test files.
  - **Security scan 49290026946: govulncheck failure** — the pre-existing main red (x/net v0.64.0 + toolchain 1.26.12) named by d2bef7cc5's lane; it passed again by the 13:46Z CI run (49300801131).
- **The `review / review` red at the docs head (run 49300801438, job 151692264737) is infra, not content:** `User agentic-actor-coder[bot] does not have write permissions` — the AI-review bot's post step; the PR's review verdict stands APPROVED from run 49290027480 (12:49Z).
- **Post-fix CI (lint-fix head 4e67862ce, 14:0xZ):** the **5th consecutive Secrets Integration green** — run **49304576962**, job **151705784253**, "pkg/secrets integration (Postgres + Redis)" success (kill-tests-for-pkg/board green at the final head, dead-code removal included); **Lint green** (run **49304576716**, job **151705933642**) — the sentPayload red closed; **Security scan green** (49304576701: gitleaks + govulncheck + Trivy all success). The SDK canary lane at this head stays red until the MCP-scanner lane (tsk-wayward-whistle-sweeps) merges — cross-lane dependency, not this PR's content.

## Key decisions

- **Scope the pin, don't truncate per subtest.** Truncating in subtest setup would mask the class (the sweep's DB-wide scan is PRODUCTION behavior — a real deployment sweeps every lapsed row); the honest pin is "this episode nudges exactly once for ITS task", which the encoded lever now exercises on every run.
- **Leftover row in a foreign workspace.** Mirrors the CI shape (earlier tests' workspaces) and avoids DRR/claim-pick interactions with the pin's own workspace (an unclaimed same-workspace row could be claimed by the pin's own `ClaimNext`).
- **`aborter.count()` left DB-wide deliberately:** the wedge verdict requires scripted `NudgeMarkKnown` evidence; unscripted leftovers can never reach the abort arm (observed in the CI red — only the count assertion fired). Documented here rather than churned.
