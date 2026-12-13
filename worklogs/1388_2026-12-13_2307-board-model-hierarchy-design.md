# Worklog: #2307 board model hierarchy — design & scoping

**Date:** 2026-12-13
**Session:** Design story `tsk-junior-sequoia-thirsts` (epic "Board model hierarchy —
project/epic/story model refs (#2307)", project `prj-heavy-jockey-verifies`) — the
prelim/scoping pass: confirm/amend rulings R1–R5, land the design doc, patch the five
implementation stories' charters. No production code changes (doc + story patches only).
**Status:** Complete — PR #2308 APPROVED by the automated AI reviewer (round 5, head
`80e82e9ae00443c129737e05589e6346f752f069`; never self-merged — the orchestrator/operator
merges).

---

## Objective

Turn issue #2307's requirement (model selection for board work configurable at project and
epic levels with per-story override, harness-agnostic, defaulting to the creating session's
model) into an implementable spec: a design doc in `design/` covering storage schema,
resolution chain, write validation, application points per harness, read rendering,
REST/OpenAPI/TS SDK parity, migrations, and a test plan mapping every born-red acceptance pin;
plus concrete charter patches for every implementation story on the epic.

---

## Work Completed

### Grounding (the mandatory reads + the code walk)

- Read README-LLM.md's discipline sections (Rule 0 TDD, 0b git identity, branch/PR workflow,
  worklog requirements, multi-agent workflow), COORDINATE.md's active-claims table, and
  issue #2307 + #2306 in full.
- Set the worktree discipline per the orchestrator's directive FIRST:
  `git -C /workspace/llmsafespaces fetch origin && git worktree add -b feat/2307-design
  /workspace/wt-2307-design origin/main` (base `0d575da0d`). All reads/edits/commits moved
  into the worktree; the shared clone was never modified (reads only, same commit).
- Walked every grounding anchor the issue names and verified them at `0d575da0d`:
  `pkg/board/config.go` (the key-shaped project config + RoleDirectory pattern +
  defaultWorkerSlots user-tier refusal — the exact mirror for a project-only `model` key),
  `rows.go`/`store.go` (task/epic/project column + scan shapes), `engine.go` (claimOnce →
  spawnAfter → spawnSync → spawner; the persona attach pattern claim.Model copies),
  `board_spawner.go` (spec["agent"] dispatch shape), `workflow_execute.go` execAgentNode
  (the board-worker early-return arm the model application must precede), `spec.go`
  AgentNodeData, `board_worker_comms.go` (the #1959 bounce re-dispatch seam — the
  existing-session claim surface), `proxy_actions.go`/`proxy_sessions_act.go` (the
  API→agentd Act/SwitchModel wire + modelRefFromABI), `sessionstate_wiring.go` opencodeActor
  SwitchModel (providerID key), `pkg/agent/pi/{adapter.go,transport.go,modelsclient.go,
  sessionfile.go}` (set_model, ErrModelPushSpawnBounded, the session ledger's model()),
  `models_handler.go` (the PUT /model optimistic-persist + catalog-degraded precedent,
  resolveCatalogModel, modelCacheTTL), `board_automation_manager.go` (managerActor carries
  SessionID/WorkspaceID — the #2258 seam the creator snapshot rides), `abiclient`
  (GetSnapshot/Act), migrations 000042/000049/000056/000065 (config-key CHECK relaxation
  conventions; next free number 000066), `board_payload_schema.go`, `pkg/mcp/client.go`
  DTO mirrors, OpenAPI BoardTask schema, TS SDK types.

### Design doc

- Landed `design/0077_2026-12-13_board-model-hierarchy.md` (next free number after 0076;
  design-doc numbering is manual — repolint gates worklog sentinels and migration/mirror
  sync, not design numbers).
- §1 rules on every recommendation: R1 CONFIRMED + the REST-created-null refinement;
  R2 CONFIRMED (pure read-time chain, no denormalization); R3 CONFIRMED + two refinements
  (catalog-read-conditional validation with optimistic persist on unreadable catalogs — the
  models-handler precedent; the stale marker as a read-edge stamp via a 60s-TTL catalog
  cache — the archived_set_stale class); R4 CONFIRMED + the claim-surface amendment (the
  existing-session surface is the bounce re-dispatch + pending_input resume arms, not a user
  claim verb) + the reviewer ruling (story's resolved model applies; wrap-up rows inherit
  epic → project → creator); R5 CONFIRMED. §1.6 rules the #2306 shared-helper question:
  shared {value, source} contract, local chains (rationale in the doc).
- §2 storage: migration 000066 DDL (tasks/epics model_ref, projects creator_model_ref, the
  board_project_config_overrides key CHECK + 'model' — project tier only, the user table
  untouched); row-shape and wire fields; the SessionModelReader seam (WithSessionModelReader,
  RoleDirectory pattern).
- §3–§6: the pure resolveModelRef chain (ModelRef/ResolvedModel types, source vocabulary),
  the ModelCatalogSource validation seam + did-you-mean + flat-id qualification, application
  points (spec["model"] + AgentNodeData.Model + the seam SessionSetModel arm per harness;
  the re-entry boardModelSwitcher; reviewer parity), the stale fallback + observability
  (never PatchConfig — the guard pin).
- §7 read rendering + parity (task/epic/project wire fields, board_get_config's
  creator_snapshot source value, OpenAPI/TS SDK/MCP/docs parity points).
- §8 lane ordering; §9 the 18-row test plan mapping every born-red acceptance pin to a
  concrete file + pin name; §10 the PersonaConfig purity guard; §11 the per-lane worktree
  file-ownership map; §12 out-of-scope.

### Story patches

- Patched all five implementation stories on the epic via board_update_story
  (charter-level: the design-doc pointer, the lane's exact file paths / DDL / signatures /
  pin locations, and the mandatory worktree discipline propagated per the orchestrator's
  directive). See Next Steps for the lane keys.

### Owner directive fold (2026-12-13, orchestrator directive #2)

- Design 0077 gained §11.1 ("Ops posture until the key lands"): before ANY of this lands,
  board-spawned workers take their model from the platform agent role (the in_progress role
  spawns glm-5.3); the owner may flip the platform agent roles (in_progress/reviewer/wrapup)
  to glm-5.3-flash platform-side for role-level coverage before the feature lands. This
  project (prj-heavy-jockey-verifies) predates the feature, so its creator_model_ref is NULL —
  the explicit project-level set is REQUIRED once the key lands.
- The acceptance story (tsk-feral-myriad-feels) charter folded the live verification: after
  the project model key lands, SET prj-heavy-jockey-verifies's model to
  'thekaocloud/glm-5.3-flash' via board_set_config tier=project and verify a spawned/claiming
  worker actually runs it (R4 application at project level; evidence — session id + model —
  in the lane's worklog), with the owner's criterion wording carried verbatim. NOTE: the
  formal acceptanceCriteria row could NOT be added from this session — the #1946 guard
  refuses criteria replaces from a board-spawned worker session (self-certification class);
  the criterion rides the description as a MUST-HOLD line, and the criteria-row addition is
  flagged for the orchestrator's manager route.

### PR review round 1 (the automated AI reviewer, verdict CHANGES_REQUESTED → remediated)

- Four `docs-truth` findings, all one class: symbols cited that do not exist —
  `NewAbiClient(baseURL, pw)` (§5.2; the real seam shape is `abiclient.New(httpClient, baseURL)`
  with a local Basic-auth RoundTripper twin — the `newUsageStreamClient` pattern), `boardTaskPatch`'s
  "anonymous family" (§7.2; the real DTO is the shared named `boardTaskRequest`, board.go:618,
  bound at :638/:732), `cmd/workspace-agentd/seamclient.go` (§11; the real seam is `seam_client.go`,
  both arms, and `pkg/agent/seamclient.go` is a different package's seam), and `pkg/engine`
  (§9 row 17; the board engine is `pkg/board`). All four fixed in the doc, plus one self-caught
  sibling: §5.2's `pending_exit_manager` reference → the real resume site is `pendingCoupling`
  (reconciler.go:1984), and §5.2's transport naming pinned precisely (usageAuthTransport vs the
  canary's basicAuthTransport — one local twin per consumer).
- The reviewer's summary: the DDL matches the 000056 CHECK lineage, 000066 is genuinely the next
  free number, ~30 anchors traced to the cited lines, all four findings one-line corrections.
- The same wrong references had propagated into three story charters (storage: service.go:1029 →
  config.go:1029; application: the NewAbiClient + resume-site cites; surfaces: boardTaskPatch) —
  re-patched those charters with the corrected symbols so no lane builds against a phantom.
- govulncheck RED on the PR is GO-2026-7052 (golang.org/x/net@v0.62.0) — a main-level dependency
  finding, unreachable from a docs-only diff (all build/test jobs skipped by the docs-only
  detector); flagged on the PR for the operator rather than bumping a dep in a design lane.

### PR review round 2 (verdict CHANGES_REQUESTED → one finding, remediated + one self-caught)

- Round 1's re-review verified ALL four round-0 fixes landed clean, and raised ONE new
  docs-truth finding: §7.2's MCP bullet cited a `BoardTaskBody` mirror that does not exist —
  the task-body mirror of `boardTaskRequest` is `BoardStoryBody` (`pkg/mcp/client.go:1188`,
  used at `board_tools.go:827`/:904). Fixed (one-word rename) + a DRIVE-BY recorded for the
  surfaces lane: the stale coupl comment at `cmd/workspace-agentd/board_payload_schema.go:22`
  names the same phantom `BoardTaskBody` — that file is the surfaces lane's; the design's §7.2
  now instructs the comment fix when the lane touches the file. The surfaces charter re-patched
  with both.
- Self-caught in the same pass (the class the reviewer's round-1 trace confirmed but did not
  flag — `GetSnapshot` exists, its payload doesn't carry a model): §1.4/§2.3/§5.2 cited
  `abiclient.GetSnapshot → Session.Model` for the comparison/creator-snapshot reads, but
  `SessionSnapshot` (`abi.pb.go:515`) holds status/busy facts only — NO model. Fixed at all
  three sites to the harness-agnostic `agent.Adapter.GetSession` (the HarnessRouter's
  per-workspace dispatch — the same read the REST GetSession route uses, proxy_handlers.go:694;
  pi folds Session.Model from the sessionfile's latest model_change, the #2227 note;
  opencode reads the harness session row). The application charter re-patched with the same
  fix. The SWITCH still rides `Act(SwitchModel)` over the abiclient — only the model READ
  moved. (Round 3 below supersedes the read's final form — the GetSession step was the
  halfway point; the 2.x row-read finding moved it to a dedicated SessionModelRef arm.)

### PR review round 3 (verdict CHANGES_REQUESTED → one finding, remediated)

- Round 2's re-review (on head a4f3e9cbc; the d5d2ef678-head review run itself FAILED at
  'Verify review submitted' — a review-infra flake, no review posted) verified ALL prior
  fixes clean and raised ONE new, substantive docs-truth finding: §2.3's blanket claim
  'both adapters serve the model on GetSession/ListSessions' is contradicted by the
  opencode adapter's own 2.x arm — `sessionFromInfoV2` deliberately leaves `Session.Model`
  nil on 2.x ROW reads (the anti-fabrication posture: a row read must not fabricate a
  model), so on an opencode 2.x pod the creator-snapshot reader would silently store NULL
  for a session that HAS a model (R1 dead) and §5.2's comparison would read nil ⇒ every
  re-entry resolves 'differing' (the same-model no-op never fires).
- Fixed by pinning the MODEL READ to a dedicated per-session surface — a new
  `agent.Adapter.SessionModelRef(ctx, userID, workspaceID, sessionID)` arm: the opencode
  arm IS `Client.SessionModelRef` (`pkg/agent/opencode/loopback.go:765` — the read that
  resolves the model on BOTH generations via its own `isV2Server` dispatch, the exact
  purpose-built source); the pi arm is the live `get_state` fold (round 4 below refined
  the attribution). Row reads (opencode 2.x nil by design) and `SessionSnapshot` (no model
  at all) are explicitly NOT this seam's source.
  §1.4/§2.3/§5.2 all corrected; §5.2 also pins the nil-comparison rule (a nil read with a
  resolved story model ⇒ the switch fires; the story's model wins, never a silent
  mismatch). The application charter re-patched to match (r3).

### PR review round 4 (verdict CHANGES_REQUESTED → one one-phrase fix, remediated)

- Round 3's re-review (head 36034bcdd) verified ALL six prior findings fixed and raised one
  new docs-truth finding in my own r3 rewrite: §2.3 attributed the pi model fold to
  GetSession's source wrongly — pi's `GetSession` folds the model from the LIVE `get_state`
  RPC (`sessionFromState`, adapter.go:757–762), while the sessionfile fold (`adapter.go:140`,
  the #2227 note) belongs to **ListSessions** (the zero-attach, works-while-pi-is-down
  source). The two have different availability contracts. Fixed: §2.3 (and §11's application
  row) now pin the pi arm of the dedicated model read to the `get_state` fold — the LIVE
  current-model read; the sessionfile fold is explicitly NOT this seam's source (a pi-down
  read is an ERROR surfacing §5.2's failure arm, never a silent nil). The application charter
  re-patched to match (r4).

### PR review round 5 (verdict APPROVED — the terminal round)

- The re-review on head `80e82e9ae` verified ALL seven prior findings fixed at that head
  (including the r4 remediation's own new claims: the pi-down read IS an error — GetSession
  has no file fallback, the transport resolve and the get_state RPC both error, the file
  fallback lives only in ListSessions/CountMessages; `Client.SessionModelRef`'s
  both-generations dispatch via `sessionModelRefV2`, loopback_v2.go:519), independently
  re-verified the untouched sections, and returned **APPROVE**: "The spec is ready for the
  five implementation lanes." The reviewer's merge posture: never self-merge — the
  orchestrator/operator merges.
- The full review arc: round 0 (4 phantom symbols) → round 1 (1 phantom + all 4 verified
  fixed) → round 2 (the substantive opencode-2.x model-read finding + all prior verified) →
  round 3 (my r3's pi-fold attribution, all prior verified) → round 5 (all seven verified,
  APPROVE). One review-infra flake in between (the d5d2ef678-head run failed at 'Verify
  review submitted' — no review posted; the next head's run covered it).
- CI at the approved head: Lint pass, docs-only detector correctly skipping every
  build/test job, Gitleaks/Trivy pass; govulncheck RED is the pre-existing main-level
  GO-2026-7052 dependency finding (unreachable from this docs-only diff — flagged on the
  PR for the operator).

---

## Key Decisions

- **`model` is a project-tier-only config key** (refused at the user tier) — the exact
  defaultWorkerSlots asymmetry mirrored: the chain has no user level, so a user-tier key
  would render "effective" values the engine never honors.
- **The creator snapshot is captured in the board service** (Actor.SessionID +
  WithSessionModelReader seam), never a payload key — REST-created projects store NULL
  (honest absence; the dispatch then carries no model key = today's behavior).
- **Optimistic persist when the catalog is unreadable at SET time** (the PUT /model
  precedent) — a 400 against a catalog we could not read is the documented anti-pattern;
  the spawn-time stale check is the net.
- **Stale marker = read-edge stamp** (never stored), spawn/claim = the fallback authority
  (no model key on dispatch = the workspace default). A model_apply_failed spawn does NOT
  retry model-less (unlike the A8 persona degrade) — a model fallback is a silent contract
  break; the contrast is pinned.
- **Claim-switch failure falls back to the fresh-worker spawn arm** (the bounce's existing
  fallback) — the story's model is the contract; a silent mismatch is what R4 exists to kill.
- **Reviewers run on the story's resolved model** (issue default confirmed; wrap-up rows
  inherit epic → project → creator — no special case).
- Deviations from the issue's recommendations are stated in the doc's §1 with rationale
  (REST-null arm, claim-surface amendment, catalog-conditional validation, #2306 helper
  deferral).

---

## Blockers

None.

---

## Tests Run

None — this is the docs-only design lane (no production code changes by charter). The design
doc's §9 IS the test plan; the implementation lanes execute it born-red. `make repolint` +
the pre-commit hooks run on this lane's commits (docs + worklog + COORDINATE.md only).

---

## Next Steps

1. ~~Iterate the design PR with the automated AI reviewer to APPROVED~~ — DONE (round 5,
   head 80e82e9ae; never self-merged — the orchestrator/operator merges; if the PR bitrots
   before merge, rebase onto fresh origin/main and re-push, never force-push).
2. The implementation lanes (each in its own worktree off origin/main, per the propagated
   discipline in their patched charters):
   - `tsk-spurious-zinc-triumphs` — storage: `/workspace/wt-2307-storage`,
     `feat/2307-storage`.
   - `tsk-spurious-snorkel-indicates` — resolution/validation:
     `/workspace/wt-2307-resolution`, `feat/2307-resolution`.
   - `tsk-meek-elephant-notices` — application: `/workspace/wt-2307-application`,
     `feat/2307-application`.
   - `tsk-claret-spangle-leaves` — surfaces (MCP/REST/OpenAPI/SDK):
     `/workspace/wt-2307-surfaces`, `feat/2307-surfaces`.
   - `tsk-feral-myriad-feels` — acceptance pins + docs + guard: `/workspace/wt-2307-acceptance`,
     `test/2307-acceptance`.
3. After merge: `git worktree remove /workspace/wt-2307-design` (worktrees are disposable).

---

## Files Modified

- `design/0077_2026-12-13_board-model-hierarchy.md` (NEW — this session's deliverable)
- `worklogs/1388_2026-12-13_2307-board-model-hierarchy-design.md` (NEW — this worklog)
- `COORDINATE.md` (claim row for this lane)
- (Story charters patched via board_update_story — outside the repo, on the Sprint Board)
