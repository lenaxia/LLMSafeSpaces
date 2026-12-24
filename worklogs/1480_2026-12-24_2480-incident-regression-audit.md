# Worklog NNNN (sentinel) — the #2480 incident-class behaviors' regression audit (AUDITOR-C)

- **Date**: 2026-12-24
- **Task**: the incident classes' regression audit, manually dispatched by the orchestrator (issue #2480's audit lane — the sibling of the G1–G4 fill lanes)
- **Branch**: `audit/2480-incident-regression` (worktree `/workspace/wt-audit-c`, off origin/main @ `ae2161865`)
- **Deliverable**: `reports/audits/2480-incident-regression-coverage.md` — the per-incident coverage table (the incident × {the pins, the CI, the born-red, the live verification}) + the findings' inventory, the live-verification gaps at P1
- **Ref**: PR Refs #2480 — never self-merge, the review lane owns the merge

## §1 The charter

Audit EACH incident-fixed behavior's regression coverage on four dimensions: (a) the fix's pins' presence; (b) the pins' CI execution (the tier inclusion); (c) the pins' born-red evidence (the A/B proof); (d) THE LIVE-FLEET VERIFICATION (the fix verified on the deployed fleet — the .71/.72/.73-era behaviors). The inventory: #2420's six stability classes (the cache eviction, the liveness-renewal, the litellm storms, the wake cadence, the stillborn re-validation, the refresh turn-cut), #2446's readiness, #2464's defaults, #2469's streaming, #2470's registration, #2447's presence, #2443's pending-input — twelve incident-fixed behaviors.

## §2 The method (read-only; every cell verified first-hand)

- The worktree fetched fresh (`origin/main @ ae2161865`); every pin name grep'd in-tree at file:line (the map: the stillborn `TestPin_MS_*` × 3 files, the renewal `TestPin_RP_*` × 4, the QW battery + hub + restorer + chart, the RR family × 9 + the compose pin, the BC family + chart surface, the .2446 six-file family, the configwriter family, the .2469 families + the real-binary pin, the spawner + sweep pins, the presence-chunk pins, the `TestPin_PI_*` × 9 + the unit set).
- The CI tiers read from `.github/workflows/ci.yml` (the Board-suite PG filter union at :581 — `TestPin_RP_|TestPin_PI_|TestPin_QW|TestPin_IndexSweep|TestPin_RegisteredClaim|TestPin_PhraseForm` — the hub step :583–584, the real-binary step :830–832 `PIN_IS_2X`-gated, the frontend-test job :589+, the helm install :259/:497, the `./...` lanes :285/:510) + `e2e-pr.yml` + `release.yml`.
- The born-red records read from the fix lanes' worklogs (1451, 1455, 1457, 1458, 1459/1460, 1461, 1464/1465, 1468, 1469, 1471, 1472) + the PR/CI records (#2441's mutation, #2452's RED postures, #2437's counted matrix + CI-caught red, the acceptance sweep 1462).
- The live-fleet evidence searched across: the issue threads (#2469's full timeline incl. the reopen/close comments, #2470, #2443, #2446, #2464, #2420's acceptance comment), the worklogs, the CHANGELOG release trains (.64/.71/.72/.73), and the PR merge records (#2471/#2474/#2475/#2476/#2478's timestamps). MISSING is recorded only where no post-fix fleet leg exists in ANY record.

## §3 The verdict (the table is in the report)

- **(a) the pins: 11/12 present** in this repo (the litellm-storm class's pins live on talos-ops-prod #2975 by design — zero pins here).
- **(b) the CI: 12/12 execute** where pins exist (the PG-filtered Board suite carries classes 2/4/10/12 BY NAME; class 9's real-binary pin has a dedicated step; the rest ride the `./...` and frontend tiers on every PR). History note: the QW/hub families were LANDED-BUT-NEVER-EXECUTED until worklog 1459's executor restoration — the recurrence risk is G4's gate (open PR #2484).
- **(c) the born-red: 11/12 first-hand A/B** (class 3 n/a — config pins; class 9's iteration-1 A/B was real-but-over-an-INVENTED-wire-shape — the fake e2e was born-red while the fleet rendered nothing; iteration 2 re-grounded every pin on the REAL captured 2.x vocabulary).
- **(d) THE LIVE-FLEET VERIFICATION: 1/12 present, 11/12 MISSING.** The one present cell: #2420-5's opencode leg (worklog 1455 §10 — the LIVE MATCH: probe story `tsk-pallid-larkspur-speeds`, fresh spawn `pristine-barn-folds` booted the tier-applied non-flash ref, wake-driven, zero polling), with the pi leg's honest fleet-boundary record (sidecar-only; the live leg is not a lever the fleet supports). The contrast: #2476 (SetModel, .72) is the only .71–.73-window fix with a recorded cluster-side verification — and it verified the ROUTE by hand, not the automated push.

## §4 The findings (P0 = the merge-floor impairment; P1 = the live-verification gaps — the highest-priority CLASS; the table is in the report)

- **P0 (discovered during the audit, first-hand)** — main's Makefile is UNPARSEABLE (`<<<<<<< HEAD` at :733, the #2484/#2489 landing window), so Lint reds at parse on every PR and the process merge-gate (green checks + reviewer APPROVE, ci.yml:237–239) blocks merges platform-wide until the marker is resolved. The incident pins' EXECUTION is intact (the Board-suite PG job and the test lanes run literal `go test`, make-free, no `needs: [lint]`); the parse blast radius is Lint/repolint + the test job's trailing openapi-validate (:329) + ABI (:677/:684) + SDK-contract (:912). The audit's own PR reds on it docs-only. Owner/orchestrator action; recorded per the audit's completeness obligation.
- **P1 (11 items)** — the incident-fixed behaviors without live verification: #2469 iteration-2 (the flagship: the symptom survived fix-1 on the .71 fleet; the issue closed 04:43Z citing v0.44.72 BEFORE the render fix merged 06:36Z and shipped in .73 at 08:32Z — "the owner's streaming test is valid on the .72 fleet" is not a verification and .72 lacks the render fix); #2470 ("rides the next train" — no post-deploy leg); #2447 (the blind-presence storm was live; the healing never observed); #2443 (the `pendingInputExit` post-deploy render was a PREDICTION); #2464 ("searches and fetches out of the box" asserted without a probe); #2446; #2420-4 (the automatic-delivery cadence — the incident's signature — never observed post-fix); #2420-6 (the boot replay never observed firing on a real cut); #2420-1; #2420-2 (+ the drive-side lapse-reclaim meta-finding from worklog 1455 §9 never dispositioned); #2420-3 (no live-traffic verification in either repo's records). Each with the REQUIRED leg named in the report §3-P1.
- **P2** — (2.1) class 3's zero in-repo regression coverage (the cross-repo drift risk, nothing here notices a talos-config revert); (2.2) the landed-but-never-executed recurrence class (the broad-`./...`-lane riders — `TestPin_RR_*`, `TestPin_BC_*`, `TestBoardSpawner_*`, the presence-chunk pins, `TestWakeRestorer_*` — are one rename from silent green until G4's gate lands); (2.3) born-red must bind to the REAL wire shapes (the iteration-2/G2/G3 pattern as the bar).
- **P3** — (3.1) the #2469 closure's release attribution contradicts the CHANGELOG (the render fix rides 0.44.73, not .72) — the record needs the correction + the re-open-or-verify until the fleet leg lands; (3.2) the fleet's observed version ceiling in the records is v0.44.72 — the .73-era fixes (#2474/#2475) are likely UNDEPLOYED, so their P1 legs are blocked on the deployment itself.

## §5 The boundaries

- The audit is READ-ONLY: no production code, no pins, no CI edits, no fixture changes; the cited pins are quoted at their landed file:line and untouched.
- Dimension (d) is an EVIDENCE audit — the fix's live verification present or missing in the records; the audit did NOT run fleet probes (the fleet is the deployed environment; the required legs are named for the owner/orchestrator to dispatch).
- The G-lanes' landed work (#2481/#2482/#2483 merged, #2484 open) is assessed only as it bears on dimensions (b)/(c) — it does not substitute for (d).

## §6 The verification of THIS lane's own artifact

- Every quoted pin name verified present in-tree at the cited file:line this session (grep across the worktree).
- Every CI filter/step line number verified against `.github/workflows/ci.yml` at this head.
- Every timestamp cited (#2471 11:57Z, the reopen 23:07Z, the closure 04:43Z, #2475 06:36Z, #2474 00:39Z, #2478/0.44.73 08:32Z) verified against the PR/issue API records.
- The P0 verified first-hand: `git show origin/main:Makefile` line 733 is a literal `<<<<<<< HEAD` (the #2484 c816c1ae2 / #2489 4aa22318b window); the branch's own Makefile parses clean (the local repolint pre-commit green); the PR's Lint red `Makefile:733: missing separator. Stop.` is the merge-preview state, not this diff.
- The CHANGELOG's .71/.72/.73 sections read; the .72 section's content verified (SetModel push — NOT the render fix); the .73 section verified (the render fix + the registration fix).
- Docs-only diff: `reports/audits/2480-incident-regression-coverage.md` (NEW), `CHANGELOG.md` ([Unreleased] entry), `COORDINATE.md` (the claim row), this worklog (NEW).
- repolint discipline: this file carries the literal `NNNN_` sentinel (the post-merge bot owns the number).
