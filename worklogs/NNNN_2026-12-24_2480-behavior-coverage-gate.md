# Worklog — #2480 G4: the coverage-completeness gate (the contract's behaviors × the executed pins, asserted at PR time)

Lane: #2480 G4 lane (the coverage-gaps issue's gate) · worktree `/workspace/wt-g4` · branch `feat/2480-coverage-gate` off origin/main @ 9ff8cf7ed · 2026-12-24

## 1. The charter

Issue #2480's five-mist inventory, mist 5: **"No gate asserts behavioral-coverage completeness. The drift gate pins fixtures to the binary; the review verifies diff correctness; nothing asks 'does the contract enumerate every user-visible behavior, and does every enumerated behavior have an executed pin at every layer it crosses?'"** — G4's fill: the gate, implemented in `cmd/repolint`'s check set (the repolint pattern: the behavioral-coverage check beside the changelog duplicate-heading guards), following the drift gate's fixture-pinning shape (`pkg/agent/pi/driftgate_test.go`: a declarative manifest held bidirectionally to its source, drift reddens in both directions).

The gate's product: **the contract's behaviors (`docs/harness-behavior-contract.md`'s enumerated B0–B9) × the executed pins (each behavior's pin files' existence + the pins' CI execution — the battery's/tier's inclusion)**. EACH behavior's coverage asserted at PR time; the missing pins' machine detection — the #2469-class prevention (the render behavior entered the contract late and no gate noticed the pins were absent; a behavior now cannot enter or leave the enumeration without its executed pins moving in the same PR).

## 2. The design (two declarative sources, held to each other)

- **The enumeration** — parsed from the contract itself (`^### B<n> —` headings + the `**B<n> —` bold statement of the meta-rule B0), so the contract stays the vocabulary's single source of truth. Zero parsed entries = a gate error (a heading-shape restructure must never turn the gate into a silent no-op — the half-dead-leg lesson applied to the gate itself).
- **The manifest** — `docs/harness-behavior-pins.json` (NEW), one row per enumerated behavior declaring its pin FILES and the LANE that executes each (`battery-tier1` / `battery-tier2` / `vitest` / `playwright` / `ci-origin-pin` / `ci-pg-board`). Curation rule (stated in the manifest): rows cite contract-cited pin files verified in-tree — never prose summaries.
- **Bidirectional pinning** (the drift-gate shape): every enumerated behavior must have a row (the missing-pins RED); every row's id must be enumerated (stale rows RED); a `meta: true` row (B0) is the one ledgered zero-pin row and its reason must survive (the parity gate's ledgered-absence convention, contract §1.3/§5 rule 8).
- **Per-pin verification**: the file must exist (no `..`/absolute escapes); the declared lane's surface must actually include the pin — battery legs match the pin's package and, when the leg carries `-run`, the selector must match ≥1 of the pin file's own test funcs (go-test MatchString semantics, with Make `$$`→`$` unescaping) AND the manifest's selector must appear in the leg's regex (manifest ↔ Makefile agreement); ci.yml filter lanes verify by selector containment (the suite-method pins — `TestBoardSuite/TestSlotGate_` — cannot be name-matched; the filter-extension convention #2420/#2470 is the address form); the vitest lane requires the pin under `frontend/src` + the `npx vitest run` surface; the playwright lane requires the pin under `frontend/tests/e2e` (the config's testDir) + the `npx playwright test` surface. A bare `./...` package token matches nothing by design — lane inclusion must never be vacuous.

## 3. The gate's FIRST finding (the authoring run proved the point)

Running the manifest against the landed tree reddened with **14 violations** — the tier-1 battery's legs did not include every contract-cited pin family, and one CI lane omitted a contract-cited filter. Every one closed in this PR:

- **B1**: the wake attempt-lease pin (`api/internal/app/board_subscription_matcher_test.go` `TestBoardWakeWorker_AttemptLeaseSerializesReplicas`) — cited by the contract for B1, never run by the battery (the leg ran `TestPin_2118` only); miniredis/fake-DB harness, joins untagged. The leg's selector now carries it.
- **B2**: the pi + opencode turn-failure translation matrices (`turnfailure_pins_test.go` ×2) — the §6 tier-1 column's named families, absent from the battery. New legs.
- **B3**: the phantom-busy heal matrix (`api/internal/handlers` `TestReconcileSessionState`) — new leg; and the slot-gate lapsed-lease pins (`pkg/board/slot_gate_live_pins_test.go`, BoardSuite methods, PG-gated) — the CI PG lane's `TestBoardSuite/(…)` run-filter did NOT carry `TestSlotGate_`; extended (the #2420/#2470 filter-extension precedent).
- **B6**: the authority's replay pins (`sessionstate/replay_test.go` — the leg ran `TestReseed` only) and the ABI client's stream-resume pins (`pkg/abi/abiclient/client_resume_test.go` — the full suite's `./pkg/abi/...` lane ran them, but the contract's named battery did not). Legs added/extended.
- **B7**: the opencode turn-resume supervisor pins (`turn_resume_v2_test.go` `TestV2TurnResume`). Leg extended.
- **B8**: the API history cursor-walk pins (`proxy_history_pagination_test.go`, `paginate_contract_history_test.go`) + the opencode cursor walk (`verifydelivery_test.go`). Legs added/extended.
- **B9**: the ENTIRE behavior was battery-absent (the battery's "B9-B13" label is the 2026-12-18 fleet-bounds numbering, not the contract's B9) — the emission-register pins (`TestPin_ER_`), the translator pins (`translate_text_stream_2469_test.go`), the reference-fold pins (`fold_text_stream_2469_test.go`) gained legs; the real-binary pin's lane (`ci-origin-pin` → the origin-pin job's `TestPin_2469_RealBinaryLivestream` step) was verified present; the vitest/playwright pins verified lane-included.

The second first-hand proof: authoring the B6 abiclient leg I initially wrote the selector `TestReplay|TestRing` — the gate REDDENED because the file's real tests are `TestStreamResume*`/`TestStreamReseed*` (an early grep had mixed files). The half-dead-leg rule caught the gate lane's own authoring error before it could ship.

## 4. The pins (the gate's own, born-red per #2416)

`pkg/repolint/harness_behavior_coverage_test.go` (NEW, 21 tests) — every detection arm demonstrated red against fixture trees, per `docs/testing/bug-to-pin-procedure.md`:

- CleanTree (3 behaviors × 2 pins green, the enumeration parses headings AND the bold statement, the report cites #2480) · MissingRowReddens (the #2469 class: an enumerated behavior with no manifest row) · MissingPinFileReddens · HalfDeadSelectorReddens (the battery leg names none of the pin's tests — the r0 review's class) · SelectorDisagreementReddens (manifest selector vs leg regex) · MakeDollarEscaping (the `$$` end-anchor honored: a renamed test no longer matches `TestProvider429$$`) · StaleRowReddens · MetaRowNeedsItsReason · MetaRowWithoutPinsIsFine · EmptyEnumerationIsAnError (the gate's own breakage is an ERROR, never a silent green) · VitestPinShapeAndSurface (outside frontend/src / surface gone) · PlaywrightPinShape (outside testDir) · CILaneSelectorInclusion (the filter carries → green; drops → red) · **CILaneHalfDeadSelectorReddens (review r0's finding, #2484 — see §4a)** · **GreenEmptyLegReddens (review r0's no-selector escape, #2484 — see §4a)** · UnknownLaneReddens · DuplicateRowReddens · PinPathEscapeReddens · MissingManifestIsAnError (the manifest is load-bearing once the contract is landed) · SubtreePackageTokenMatches (`prefix/...` subtree form; bare `./...` matches nothing).

### 4a. Review round 0's finding and the fix (the half-dead rule completed)

The r0 AI review (request-changes @ b62ecb3d6, finding `ci-lane-half-dead-selector`) verified by trace that the half-dead-leg rule was implemented ONLY for battery legs carrying `-run`: the CI lanes (`ci-origin-pin`, `ci-pg-board`) verified inclusion by selector containment alone (the collected test names never consulted), and `-run`-less battery legs by package match alone (emptying the package's tests — or dropping the leg's `-tags integration` so a tagged package compiles to "no test files" — left the gate green). The exact shape the PR claimed to redden, unimplemented for 2 of the 6 lanes plus the `-run`-less legs — and the two pins whose ONLY execution is a CI lane (the B9 real-binary pin, the B3 slot-gate pins) were the exposed ones.

THE FIX (this round): `verifyGoPinInLines` enforces name existence in EVERY branch —

- **tag eligibility per test name**: each test inherits its FILE's `//go:build` posture (requires/excludes integration; a dir pin may mix — statusprop does); a line's `-tags` argument is extracted (both `-tags integration` and `-tags=integration`, comma- or space-separated); a lane line covers only tests ELIGIBLE under its tags — the green-empty leg (tagged package, untagged line) reddens with the lever named.
- **name existence in every branch**: no-selector battery legs require ≥1 eligible test; battery `-run` selectors must MatchString ≥1 eligible name; ci filter lines must BOTH contain the manifest selector AND have it MatchString ≥1 eligible name (a rename OUTSIDE the selector's fragment reddens; a rename within it stays green honestly — go-test semantics say the lane still runs the test).
- **precise diagnosis**: zero declared tests → "declares NO test functions"; all tests gated under a tagless lane → the green-empty message; else the lane-specific message.

Born-red: the two new fixture pins (`CILaneHalfDeadSelectorReddens`, `GreenEmptyLegReddens` — 3 arms) + the real-tree A/B: every `TestSlotGate_` declaration renamed across pkg/board's four slot-gate files (the filter still carrying the fragment) → RED (`NO ci.yml run line runs its package pkg/board with a run-filter carrying the selector`); restored → GREEN. (First A/B attempt renamed only slot_gate_live_pins_test.go and stayed green — CORRECTLY: `slot_gate_review_pins_test.go`/`_internal_pins_test.go`/`slot_gate_test.go` still declare matching methods, so the lane would genuinely still run slot-gate pins; the gate's name-existence check is precise, not blanket.)

## 5. The born-red A/B on the REAL tree (first-hand, recorded)

- **Mutation A** (the missing-pins class): B9's manifest row removed → RED: `behavior B9: enumerated in docs/harness-behavior-contract.md but MISSING from docs/harness-behavior-pins.json`. Restored.
- **Mutation B** (the vanished pin): B1's `board_subscription_matcher_test.go` path pointed at `_GONE_` → RED: `pin … does not exist in the tree (lane battery-tier1)`. Restored.
- **Mutation C** (the dropped filter): `TestSlotGate_` removed from the PG lane's run-filter → RED: `NO ci.yml run line runs its package pkg/board with a run-filter carrying the selector "TestSlotGate_"`. Restored.
- **Restored tree**: GREEN — `ok: 10 enumerated behaviors × 42 executed pins all present and lane-included`. (Sandbox note: the manifest is untracked until commit, so the mid-A/B `git checkout` restore was a no-op and the file was restored from content — the final tree's manifest is the verified one.)

## 6. The new battery legs verified green first-hand (each, this worktree)

`./pkg/agent/pi/ TestTranslateAssistant|TestTranslateEntries` · `./pkg/agent/opencode/ TestTranslateMessage|TestTranslateV2Message|TestTranslateV2History|TestApplyV2IdleOutcome` · `./api/internal/handlers/ TestReconcileSessionState` · `./api/internal/handlers/ TestGetHistory|TestPaginateContractHistory` · `./pkg/abi/abiclient/ TestStreamResume|TestStreamReseed` · `./pkg/abi/abiclient/ TestPin_2469_` · `./pkg/agent/opencode/ TestPin_2469_` · `./cmd/workspace-agentd/ TestPin_ER_` · `./cmd/workspace-agentd/ TestV2TurnResume` · `./pkg/agent/opencode/ TestAdapter_CountMessages|TestVerifyDelivery` · `./api/internal/app/ TestPin_2118|TestBoardWakeWorker_AttemptLeaseSerializesReplicas` · `./cmd/workspace-agentd/sessionstate/ TestReseed|TestReplay` — all `ok`. (First attempt ran two `go test` batches in parallel and saw two spurious build failures from build-cache contention; both packages green on sequential re-run — the battery's own Make target runs the legs sequentially, so CI posture is unaffected.) `TestSlotGate_`'s pins are PG-gated BoardSuite methods — no PG server in this sandbox (psql client only), so their execution evidence is the CI PG lane's filter, which this PR extends; the gate verifies the lane's inclusion, CI runs the pins.

## 7. The contract amendment (rev 4, governance rules 1 + 8)

`docs/harness-behavior-contract.md`: the Status line carries rev 4 (2026-12-24); §5 gains rule 8 (the executed-pin manifest is part of the vocabulary — a behavior enumerated without executed pins fails the PR; the B0 ledgered absence is the one zero-pin row); §6's suite-placement paragraph gains the coverage-completeness-gate note (the manifest + the repolint check + the same-PR rule).

## 8. Verification ledger

- `go build ./cmd/repolint/ ./pkg/repolint/` clean; `gofmt -l` clean; `go vet ./pkg/repolint/ ./cmd/repolint/` clean; `golangci-lint run pkg/repolint/... cmd/repolint/...` clean (the r0-fix walk uses `os.Root` — the G122 posture — per the lint gate's own rule).
- `go test ./pkg/repolint/` FULL package green (71.5s post-fix; the 21 new pins + the pre-existing families).
- `make repolint` equivalent (`go run ./cmd/repolint`) — ALL checks passed on the landed tree, the coverage gate naming `10 enumerated behaviors × 42 executed pins`.
- The 12 new battery legs green first-hand (§6); the born-red A/B §5 + §4a; the gate's unit pins §4 (21/21 green, every arm red-demonstrated).
- `make harness-behavior-tier1` NOT run end-to-end in this sandbox (the full battery carries the tagged sendsettle leg + multi-minute suites; the touched legs individually green as listed above; CI runs the target per-PR and is the reproducible execution).

## 9. Files

- `pkg/repolint/harness_behavior_coverage.go` (NEW — the check), `pkg/repolint/harness_behavior_coverage_test.go` (NEW — 18 born-red pins), `cmd/repolint/main.go` (wired beside the changelog duplicate-heading checks), `docs/harness-behavior-pins.json` (NEW — the manifest), `Makefile` (the tier-1 battery's per-behavior legs completed), `.github/workflows/ci.yml` (the PG board lane's filter gains `TestSlotGate_`), `docs/harness-behavior-contract.md` (rev 4), `CHANGELOG.md` ([Unreleased] Added), `worklogs/NNNN_2026-12-24_2480-behavior-coverage-gate.md` (NEW — renumbered by the pre-commit leg), `COORDINATE.md` (the claim).
