# Worklog: #2309 surface parity + born-red pin sweep (design 0078 §8)

**Date:** 2026-12-14
**Session:** The parity closure for #2309 — the parity matrix verification, the OpenAPI/TS-SDK drift pins, docs/api/mcp.md parity with the recorded #1747 amendment, the TLA+ scoping decision, and the issue's born-red acceptance-pin sweep (charter: tsk-crimson-larkspur-rockets, the parity story of the #2309 epic; spec: design 0078 §8/§9/§11/§12.3).
**Status:** Complete

---

## Objective

Close #2309's parity legs with NO new behavior: verify + pin the two new
surfaces (`board_list_projects`, `board_adopt_project`) across every
column the parity matrix tracks, pin the OpenAPI/TS-SDK contract both
ways, bring docs/api/mcp.md to parity with the final tool shapes
including the verbatim #1747 amendment text, record the TLA+ scoping
decision, and map every issue pin from the deep-dive's test plan (design
0078 §9) to its green test with born-red evidence — recording findings,
never papering over.

Gates checked first: tsk-gilded-yacht-hauls (listflag) and
tsk-atomic-magnet-rambles (adoption) both `done`, both merged to
origin/main (#2322 at f2449eeb1, #2321 at b6d31d22b). Worktree
`/workspace/wt-2309-parity`, branch `docs/2309-parity-pin-sweep` off
origin/main @ b6d31d22b (the adoption merge). The shared clone was never
written.

---

## Work Completed

### 1. Ground truth: what the implementation stories already landed

The two implementation stories landed MORE of §8 than the charter
assumed (they were patched by the deep-dive after the charter snapshot):

- **The `adopt_project` parity row already exists** in
  `api/internal/handlers/board_parity_test.go` — landed by the adoption
  PR (#2321): REST `AdoptProject` + external MCP `board_adopt_project` +
  agent tool `board_adopt_project`, the live-source refusal as the
  representative deny arm (`GuardWorkspaceBinding` → 403), with the
  #1747-amendment comment in the matrix.
- **The agent-seam `board_list_projects` already rides the `board_read`
  row** — landed by the listflag PR (#2322): `board_list_projects` in
  BOTH the row's `extTools` (the external tool pre-existed; the response
  gained the provenance columns) and `agentTools` (the new agent-seam
  tool), with the §2 comment.

**Charter deviation, recorded (not papered over):** the charter asked
for "a `list_projects` row for the new agent-seam `board_list_projects`
vs the external surface's existing tool" as a SEPARATE matrix row. The
matrix's rows are §4.2 action keys; the deep-dive's own test plan (§9
pin 8) requires exactly one new row — `adopt_project` — and the
listflag story chose the `board_read`-row placement. A separate row
would either duplicate the read action's key or split `ListProjects`
out of the `board_read` row's `restMethods` (a restructure of a pinned
row that the coverage scans treat as one action). The placement that
landed satisfies the matrix's guarantees in both directions:
`TestBoardParity_ExternalMCPColumn`'s tool-set agreement pins every
registered `board_*` tool to a matrix row (so `board_list_projects`
cannot exist un-matrixed on either column), and the agent column's
registry scan enforces the agentd side. The charter's INTENT — the
matrix fails without the new tool cells — is what the born-red evidence
checks (below). No matrix restructure was made.

### 2. The born-red evidence for the landed rows (mutation-verified in THIS worktree)

The matrix pins' teeth were mutation-verified here (Rule 0 applies to
the claim, not just the original landing):

- `adopt_project` row deleted from `boardParityMatrix` →
  `TestBoardParity_Coverage` RED (reflection pins every exported
  `*BoardHandler` method to exactly one row — `AdoptProject` unravels)
  and `TestBoardParity_ExternalMCPColumn` RED (`board_adopt_project`
  registered in pkg/mcp without a matrix row). Restored → green.
- `board_list_projects` removed from the `board_read` row's
  `agentTools` → the agentd registry-scan direction RED (the tool is
  registered in `cmd/workspace-agentd/mcp_server.go:179` and must
  appear on a matrix row). Restored → green.

This is the sweep's "parity" pin evidence: the rows are green AND the
pins bite.

### 3. OpenAPI contract — the allowlist-row premise was stale; the pin is the both-directions match

`TestOpenAPIRouterContract` is GREEN at main with the adopt route
documented in `sdks/openapi.yaml` (`/me/projects/{id}/adopt`,
`adoptBoardProject`) AND registered by the contract fixture. **The
charter's "allowlist row" ask rests on a stale premise** — the deep-dive
assumed the fixture would not wire the adopt handler and the route
would need an `implOnlyAllowlist`/`specOnlyAllowlist` entry. No mismatch
exists; an allowlist entry for a matching route would be wrong (the
file's own rule: "New mismatches MUST land with a justification" —
there is nothing to justify). The pin that guards the verb BOTH ways is
the contract test's two failure arms, and both were mutation-verified
in this worktree:

- Delete the router registration (`POST /api/v1/me/projects/:id/adopt`)
  → RED ("Router has 1 route(s) not documented…" is the inverse arm;
  here the spec-only arm fires: "OpenAPI declares 1 route(s) with no
  matching handler"). Restored → green.
- Delete the spec path → RED ("Router has 1 route(s) not documented in
  OpenAPI"). Restored → green.

### 4. The EXTERNAL tool's scope-enum drift pin (the charter's remaining gap)

The charter: "drift pins for the `scope` enum on board_list_projects
(agentd strict-args/dispatch tests already pin the tool schema — assert
the EXTERNAL tool's schema here)." Two gaps found and closed:

- The external `board_list_projects` tool description (pkg/mcp) was the
  one surface still silent about the #2309 response contract (the
  listflag story enriched the agentd registry's description; design 0078
  §8's External-MCP row — "response gains provenance fields —
  pkg/mcp/board_tools.go | board_tools_test.go" — had no owner). The
  description now documents: R7 user-scoped by construction (the API key
  IS the owner; no scope switcher), the read-edge provenance columns
  (`target_workspace_name`, `target_workspace_orphaned`), the orphan
  semantics, and that the closed `workspace|user` enum is the agent
  seam's vocabulary. This is surface self-description (the tool's
  machine-readable docs), not behavior — the invariant's "no production
  code changes" is honored (the pass-through dispatch is untouched).
- New pin `TestBoardTools_ListProjectsScopeAndProvenanceDrift`
  (pkg/mcp/board_tools_test.go): the external schema carries NO `scope`
  property (mutation-verified RED by injecting one — the injection also
  trips the generic `TestBoardTools_NoClaimTokenParams` forbidden-key
  pin); the description keeps the provenance columns + the R7 no-leak
  reference (mutation-verified RED by deleting the orphan-marker phrase);
  `board_adopt_project`'s description keeps the amendment reference
  (amended 2026-12-13, issue #2309) and the retarget-closure sentence,
  and its schema keeps `project_id` + `target_workspace_id` REQUIRED
  (the owner surface has no ambient workspace — contrast the agent
  seam's stamped destination).

### 5. TS SDK — the real drift the implementation stories left

`sdks/typescript/src/client.ts` had NO adopt method (the adoption story
landed the OpenAPI path + schema; the TS SDK half of §8's TS-SDK row was
left open — the charter assigns it to THIS story):

- `board.adoptProject(id, req)` → POST `/me/projects/{id}/adopt`, typed
  `BoardProjectAdoptRequest` (`targetWorkspaceId` required per the
  spec's schema, `requestId?`), JSDoc carrying the amendment. Naming
  follows the SDK's established verb convention (`archiveProject`,
  `pauseProject` — the charter's `adoptBoardProject` is the OpenAPI
  operationId, which the TS SDK does not use as its method-naming
  scheme anywhere on the board class).
- `sdks/typescript/src/client.test.ts` gains the route/method/body pin
  for the adopt call (born-red: pre-method the call fails — the mock
  assertion never sees the adopt URL).
- The `BoardProject` provenance fields were already landed by #2322
  (`target_workspace_name?`, `target_workspace_orphaned?`) — verified
  present, no change needed.
- The stale pre-amendment retarget sentence in the TS field doc
  (`BoardProjectUpdateRequest.targetWorkspaceId`) now states the refusal
  (a CHANGED binding refuses 403 — adoption is the single legal retarget
  path), matching the spec fix below.

### 6. OpenAPI spec — the stale pre-amendment retarget sentence

`updateBoardProject`'s description still read "Retargeting requires a
workspace the owning user can access (403 otherwise)" — the exact
loophole the #1747 amendment CLOSED (C1). Contradicting the amendment
in the canonical spec is a docs-parity defect, fixed in spec text only:
the description now states the refusal and points at `adoptBoardProject`
as the single legal retarget path; `BoardProjectUpdateRequest.
targetWorkspaceId` gains the omitted/unchanged-keeps, changed-refuses
description. No route/schema SHAPE change (the field stays — sending
your own current value is the legal no-op the engine accepts).

### 7. docs/api/mcp.md — parity with the final tool shapes

- Owner-surface `board_list_projects` row: the provenance/orphan
  semantics + the R7 no-leak posture + the scope-enum ownership note.
- Owner-surface `board_update_item` row: the `target_workspace_id`
  project field now states the amendment refusal (it previously read as
  a live retarget field).
- **The #1747 amendment text (design 0078 §11, VERBATIM)** now sits in
  the Sprint Board section as a blockquote beside the existing #1747
  references, under its own heading, followed by the amendment's guard
  vocabulary spelled out in house voice (`workspace_binding` 403 with
  the activate-or-delete remediation, the destination-ownership guard,
  `claim_live` 409, the plain-404 foreign-project perimeter, the
  expired-claim force-clear with attempts preserved, carry-everything).
- **New agent-surface subsection** ("The in-workspace agent surface —
  the agentd registry"): `board_list_projects` (both scope arms' leak
  closures — the pod-resolved binding for the default arm, the
  user_id-filtered-at-the-query user arm, the closed enum's
  `GuardInput` refusal, the provenance columns) and `board_adopt_project`
  (the STAMPED destination — no schema field to misspell — and the same
  guard vocabulary verbatim), rulings-referencing per house voice
  (#1747 §5 manager-grant repeal, ruling 2026-10-27).

### 8. TLA+ — the scoping decision (stated, implemented nothing)

`spec/tla/SprintBoard.tla` (217 lines) was grep-checked: ZERO hits for
`workspace` or `project` — the spec models tasks/stages/claims/
dependencies only; there is no project-binding variable to retarget.
**Decision (design 0078 §8's rationale, recorded here and in the PR):
adoption is OUTSIDE the modeled state space; NO spec change.** Modeling
impact for the core state machine: none (the engine predicates key on
the row's current `target_workspace_id`; adoption re-homes by writing
that column, which the spec never modeled). A future fleet/slots round
would add `Adopt(project, ws')` as a binding-rewrite transition.

### 9. The born-red acceptance-pin sweep (the checklist lives in the PR description)

Every §9 pin mapped to its green test + born-red evidence; the gaps the
implementation stories left (the TS-SDK adopt method; the stale spec
retarget sentence) were recorded as findings against those stories and
remediated in THIS PR as docs-parity work (no behavior change was
needed — the engine was right; the surfaces' self-description lagged).

**FINDING (verdict-level, against the owning lane — recorded, not
papered over, NOT a #2309 pin):** `pkg/board`'s integration suite
carries a deterministic pre-existing RED on pristine origin/main:
`TestBoardSuite/TestSubscriptions_ConsultResolvesEpicEdgesForTaskEvents`
(pkg/board/subscriptions_integration_test.go:186). The test's third
block simulates the post-delete_task consult ("the row is gone
post-commit") by deleting only the task's SUBSCRIPTION EDGES
(`st.DeleteEntityEdges(t1.ID)`) — it never deletes the task ROW — and
then asserts the project arm does not fire. Against the shipped consult
SQL (subscriptions.go:630 — the project arm resolves via
`SELECT t.project_id FROM tasks WHERE t.id=$1`, which the LIVE seeded
row answers), the project edge returns and the
`NotEqual("project", edge.EntityKind)` trips. Reproduced: this worktree
@ b6d31d22b (isolated, `-count=1`), pristine origin/main in a scratch
worktree (`/tmp/opencode/base-main-2309`), and at the test's OWN merge
commit f9a299bd1 (#2311) — deterministic at base. The test landed
inherently red with the code it pins; the production SQL behaves as the
test's own FIRST two consult blocks assert (a live row's project arm
fires — correct), so the test's simulation is what falls short. The fix
belongs to the owning lane (tsk-salted-musket-pricks / PR #2311):
either delete the task row through the engine's delete path before the
third consult, or pin the live-row project arm as present and pin the
gone-row arm with a real row deletion. No #2309 pin depends on it; the
#2309 integration pins (below) are green around it. NOT fixed here: the
charter's invariant (no production changes) forbids a SQL/test behavior
change in this story, and a drive-by fix of another lane's pin without
its born-red loop would be exactly the paper-over the charter forbids.

### 10. CHANGELOG [Unreleased]

The two sibling entries (adoption, listflag) were already landed —
verified not clobbered. THIS story adds the consolidated parity-closure
entry (the feature bullets the charter lists — the user-scope listing
flag, provenance/orphan marker, `board_adopt_project`, the retarget
closure — are all covered across the three entries; mine carries the
parity/docs/SDK closure). **Drive-by hygiene (mechanical, verified):**
the CHANGELOG carried 2,805 consecutive duplicate `## [x.y.z]` header
lines (a 16× header block on every release back to 0.44.20 —
worker-PR header re-insertions accumulating, introduced across #2311/
#2314 and siblings). Collapsed to one header per release; verified
byte-exact against the collapse rule (only consecutive identical
`## [`-prefixed lines removed — a programmatic reconstruction check
confirmed nothing else moved).

---

## Key Decisions

1. **No separate `list_projects` matrix row** (charter deviation
   recorded, not papered over): the `board_read`-row placement landed by
   #2322 satisfies the matrix's both-directions guarantees; the deep
   dive's §9 pin 8 requires only the `adopt_project` row. A restructure
   of the pinned `board_read` row would be churn without a guarantee
   change. Assumption validated by reading the matrix's own coverage
   contract (the file's header comment) and the two scan functions.
2. **No OpenAPI allowlist row** (charter premise stale): the route
   matches both directions; allowlists are mismatch-justifications by
   the test file's own rule. The pin's teeth were mutation-verified on
   both arms instead.
3. **The external tool's description enrichment is docs-parity, not
   production behavior**: the dispatch pass-through is untouched; the
   description is the surface's machine-readable docs (design 0078 §8's
   External-MCP row assigns exactly this file+test pair). Recorded here
   so the reviewer can adjudicate the invariant boundary explicitly.
4. **TS SDK method named `adoptProject`** (the charter's
   `adoptBoardProject` is the operationId): the board class's established
   naming is verb-first short form on every existing method; the drift
   pin is the route+method+body test, not the method name.
5. **TLA+ scoped out with the design's rationale** — no spec change
   (the grep evidence above is the impact statement).
6. **CHANGELOG dedupe rides this PR**: mechanical, pre-existing,
   verified byte-exact; the alternative (leaving 2,805 duplicate lines)
   breaks every future merge-conflict read of the file.

---

## Blockers

None. Both gates landed before this story started (checked via
board_read: `tsk-gilded-yacht-hauls` done @ #2322, `tsk-atomic-magnet-
rambles` done @ #2321).

---

## Tests Run

All inside `/workspace/wt-2309-parity` (the worktree; the shared clone
untouched):

- `go test ./pkg/mcp/ -run TestBoardTools -count=1` — ok (the new drift
  pin + the full external-tool family).
- Mutation checks (born-red teeth): description phrase deletion →
  `TestBoardTools_ListProjectsScopeAndProvenanceDrift` FAIL (the orphan
  marker message); `scope` property injection → FAIL (the schema pin);
  matrix row deletion → `TestBoardParity_Coverage` +
  `TestBoardParity_ExternalMCPColumn` RED; router-registration deletion
  and spec-path deletion → `TestOpenAPIRouterContract` RED on the
  opposite arm. All mutations restored; all suites green after.
- `go test ./api/internal/server/ -run TestOpenAPIRouterContract
  -count=1` — ok (both-directions contract incl. the adopt route).
- `make openapi-validate` — ok (see the PR for the run evidence).
- `make sdk-check` (sdks/Makefile: validate + the spec's own tests +
  the router contract test) — ok.
- `go test ./api/internal/handlers/ -run TestBoardParity -count=1` —
  ok (the matrix incl. the `adopt_project` row and the
  `board_read`-row's agent cells).
- `go test ./api/internal/handlers/ -run "TestBoardAdopt|TestAdopt"
  -count=1` — ok (TestBoardAdopt_RESTOwnerSurface,
  TestBoardAdopt_AutomationStampsDestination); `-run
  "TestBoardManager|TestBoardProjectProvenance|TestBoardList"` — ok
  (the listflag seam family).
- `go test -tags=integration ./pkg/board/ -run TestBoardSuite` — all
  #2309 pins GREEN (TestPin2309_DefaultArmShapeAndListProjectsUnchanged,
  TestPin2309_UserArm_OrphansAndProvenance, TestPin2309_NoCrossUserLeak,
  TestPin2309_ScopeRefusal, the TestAdopt_* family, TestAdopt_
  DeleteDuringAdopt_SerializedByRowLock, TestScan_NoStrayWritersOf
  ProjectTargetWorkspace, TestKill_1747_UserSurfaceRetargetClosed,
  TestDecorateProject_ProvenanceFallback2309) with the ONE exception
  recorded as the finding above (the subscriptions consult test —
  pre-existing red on pristine main, unrelated to #2309). Evidence
  precision: the ~2-minute full-suite run's captured output holds the
  complete FAIL list (exactly that one subtest) — with testify suites
  every other subtest in the run passed, and the -v stream shows the
  TestAdopt_*/TestPin2309* subtests executing; the per-pin PASS lines
  beyond that are CI's to re-certify (the pod's PG service went down
  later in the session — connection refused on 127.0.0.1:5433 — so no
  re-run was possible locally).
- TS: `npm run typecheck` (tsc --noEmit) — clean; `npx vitest run` —
  92/92 (3 files) with the new adopt pin; the born-red run
  (client.ts reverted to HEAD) failed with `client.board.adoptProject
  is not a function` (the six downstream failures in that run are the
  unconsumed once-mock cascading past the thrown call — an artifact of
  the red run only; the fixed tree is 77/77 on this file).
- gofmt/govet on every touched Go file/package — clean.

---

## Next Steps

- PR iteration to APPROVED with the AI reviewer (never self-merge) —
  the born-red acceptance-pin sweep checklist is IN the PR description
  with the pin→test→born-red-evidence table.
- The reviewer should specifically adjudicate: (a) the no-separate-row
  matrix decision, (b) the no-allowlist-row decision, (c) the external
  tool description enrichment as docs-parity, (d) the CHANGELOG dedupe
  as an accepted drive-by.

---

## Files Modified

- `pkg/mcp/board_tools.go` — the external `board_list_projects`
  description gains the provenance/orphan/no-leak contract (docs-parity).
- `pkg/mcp/board_tools_test.go` — NEW
  `TestBoardTools_ListProjectsScopeAndProvenanceDrift` (the external
  scope-enum + provenance + amendment drift pin).
- `sdks/typescript/src/client.ts` — `adoptProject` method + the
  `BoardProjectAdoptRequest` import.
- `sdks/typescript/src/types.ts` — `BoardProjectAdoptRequest` + the
  stale `targetWorkspaceId` field doc corrected to the amendment.
- `sdks/typescript/tests/client.test.ts` — the adopt route/method/body
  pin.
- `sdks/openapi.yaml` — the stale `updateBoardProject` retarget sentence
  + the `targetWorkspaceId` property description (spec text only).
- `docs/api/mcp.md` — the owner-table rows (list_projects provenance;
  update_item retarget refusal), the §11 amendment blockquote + guard
  vocabulary, the new agent-surface subsection.
- `CHANGELOG.md` — the parity-closure entry + the mechanical header
  dedupe (2,805 lines).
- `COORDINATE.md` — this lane's claim row.
- `worklogs/NNNN_2026-12-14_2309-parity-pin-sweep.md` — this worklog.
