# Worklog: the wrap-up reviewer dispatch — the A8-degraded review-lane spawn carries the verdict charter inline (autoAssignReviewer never dispatched a reviewer on the pi fleet)

- **Date:** 2026-12-16
- **Task:** tsk-tonal-shanty-tramps (epic: Live-observed platform defects 2026-12-13, `prj-heavy-mint-pearls`)
- **Branch:** `fix/wrapup-reviewer-dispatch` (off `origin/main` @ 83147ecc3 — fetched at session start; worktree created from origin/main because the pre-provisioned worktree was absent)
- **Worktree:** `/workspace/wt-wrapup-dispatch`
- **Status:** Complete — diagnosed with live fleet evidence, fixed at the dispatch layer, born-red pins red→green, CHANGELOG [Unreleased] + this worklog + the COORDINATE row. **PR #2390 open; hand off at APPROVED — never self-merge.**

---

## The incident (the charter's evidence, verified live)

Board config sets `autoAssignReviewer=true` (and the user tier carries an explicit `stagePersonas` map with `in_review` → role `e21960ed-1cbd-4c43-a724-9cc44a11e2fa`), yet NO in_review handoff on 2026-12-14/15 dispatched a wrap-up reviewer: 16+ verify-and-close rows (make-demo, sub-hierarchy, oc245, sse-resume, 429-retry, TOCTOU, tear-log, release-plumbing, the demo assets, the upstream filing) sat idle-holding their claim and fleet slot until the orchestrator manual-minted wrap-up reviewer sessions (velvet-prospect-waits, retro-pelican-drills, wayward-cathedral-masks, crystal-inn-supports, vanilla-oregano-dines, lacy-abbey-covers, profound-cathedral-recants). The idle rows rendered halted; on 0.44.44/45 they wedged to failed on lease timers.

## Diagnosis — the handoff event → reviewer spawn chain, answered leg by leg

**Is the event fired? YES — the mint always worked.** `MoveStage` resolves the target stage's persona (`stagePersona` → `personaForStage` → the explicit map's `in_review` entry or the legacy `reviewColumn=auto && autoAssignReviewer` composition → `applyPersonaRole` canonicalizes the role ref against the live directory) and `moveStageTx` mints the persona claim in the transition transaction (fresh token + lease, `claim_persona` stamped, the `persona_claim` audit event) with the post-commit spawn nudge (r1-C5). The wrap-up mint (`mintWrapUpTx`) and the reconciler's re-arm pass mint identically. Live proof: all three of today's in_review rows in `prj-heavy-mint-pearls` carry `claim_persona=e21960ed-…` stamped by live mints; `board_set_config` with the same role refs validates against the directory (the refs resolve api-side).

**Is the spawn gated on something the verify-close flow lacks? YES — the harness's agent registry.** The dispatch carries `spec["agent"] = <roleId>` (the role-only ruling's only persona dispatch shape), and agentd's A8 pre-validation consults the harness's live agent registry before the session create. On the **pi** leg the registry does not exist AT ALL: `pkg/agent/pi/seamclient.go` `AgentNames` answers the typed `ErrSeamUnsupported` ("pi has no named-agent registry (pi has no agent/persona concept)"), and `cmd/workspace-agentd/workflow_execute.go` `opencodeAgentNames` converts that into an EMPTY set **with no probe failure** — "every non-empty agent name is agent_not_found BY CONSTRUCTION" (the code's own words). On an opencode pod the registry is materialized at pod boot only (`agent-roles.json` staged by the pod bootstrap, loaded once at ConfigWriter init — "role changes take effect on the next pod boot"), so a role configured after the pod's boot refuses until the next boot. The fleet's worker harness is pi, so the gate renders `agent_not_found` for EVERY persona dispatch, permanently.

**The degrade arm manufactured the defect's final shape.** `newBoardSpawner`'s A8 arm saw `agent_not_found` + a persona and re-dispatched PERSONA-LESS (`degraded.Persona = nil`): `boardCharterPrompt` rendered "You are the worker for task X … Work the task to completion: when the work is done, move the task to in_review" — the IMPLEMENTER loop — for a claim in `in_review`. The spawned session held the reviewer claim with no verdict-channel charter: it cannot record a verdict (`board_record_verdict` procedure absent), its forward move is already behind it, and the charter teaches a loop that cannot legally advance the row (the machine enumerates no in_review→in_review). The row idle-held its claim + fleet slot; the ladder churned it (nudge → sentinel → lapse → re-arm → the SAME A8 → same degrade) to the wedge/failed terminus — the 0.44.44/45 lease-timer shape. The arm's healing promise ("the next pod bootstrap materializes the role and the next episode heals") never fires on pi — no bootstrap can materialize a registry the harness does not have.

**Did it ever work for this flow?** On opencode workspaces whose pod materialized the referenced roles: yes (the role's system prompt rides the dispatch and the reviewer behaves). On the pi fleet: NEVER since the migration — every reviewer spawn degraded to a worker charter. The manual mints were the orchestrator compensating for a permanent, silent mischarter.

**Live reproduction on the fleet (2026-12-16, ~48 seconds):** probe project `prj-glassy-musket-blooms` (config = the fleet's exact shape: explicit stagePersonas at the user tier, reviewColumn auto, autoAssignReviewer true) + probe story `tsk-lofty-myriad-ambles`. The drive claimed it; the worker advanced it to in_review at 23:41:53Z; the entry MINTED the persona claim (token `6e1da1ac`, `claim_persona=e21960ed…` stamped — resolution worked) and the spawn delivered to session `candid-diagram-dines` the charter "**You are the worker for task tsk-lofty-myriad-ambles (claim token: 6e1da1ac**…" — the persona-less worker arm carrying the persona-mint's token. Same fingerprint on the grant spawn (`vanilla-manger-covers`, the `in_progress` persona also degraded — the implementer lane's charter is at least functional, the review lane's is not). Probe artifacts cleaned up after (story/epic/project deleted; the A8-degraded session is the born-red witness).

## The fix — the review lane's degrade carries the verdict charter inline

One mechanism, one lane split, in `api/internal/app/board_spawner.go` + one field in `pkg/board`:

- `board.Claim.PersonaCharterInline` (NEW field, never set by the engine): the harness cannot carry the role's agent, so the dispatch drops the `agent` key while the CHARTER carries the persona's behavior inline.
- `boardSpawnRequestPersonalessRetry` (the A8 degrade) is lane-split: a review-lane claim (`boardClaimIsReviewLane` — an `in_review` row or a `wrapup` row) KEEPS the persona (the preamble renders — the reviewer knows its role) and flips `PersonaCharterInline`; an implementer-lane claim keeps the byte-identical `Persona=nil` worker-charter degrade.
- `boardCharterPrompt` renders the inline block for `PersonaCharterInline` claims: an honest NOTE naming the degrade (the role's agent could not be loaded, `agent_not_found`), then the pinned verdict-channel prose — `board.DefaultReviewerRoleSystemPrompt` for story rows, `board.DefaultWrapUpReviewerRoleSystemPrompt` for wrapup rows (`boardPersonaInlineCharter`) — the SAME prose the platform seeds into the built-in roles, so the degraded episode runs the role's OWN charter, not an invented substitute. The persona outcome trailer (never the implementer loop) and the shared wait-lifecycle/directive blocks follow.
- `boardSpawnRequest` omits `spec["agent"]` when `PersonaCharterInline` (the harness refused it; the second dispatch cannot agent_not_found again — one-shot by construction preserved).
- The A8 warn log now names the lane (`reviewLane=…`).

Result: the in_review handoff dispatches the wrap-up reviewer AUTOMATICALLY per the config — a reviewer-chartered session that can record the structured verdict, walk the criteria, honor the Done guard, bounce or complete — with no orchestrator action. The manual-mint path (the orchestrator creating an out-of-band reviewer session and handing it the claim token) stays available as the OVERRIDE, never the primary. On an opencode pod whose registry later materializes the role, the dispatch upgrades to the full role behavior (system prompt, tools) with zero config change.

## Born-red evidence

`api/internal/app/board_spawner_a8_degrade_test.go` reworked:

- `TestBoardSpawner_A8DegradeReviewLaneCarriesVerdictCharter` — THE born-red pin: the degraded review-lane dispatch carries no agent key, keeps the persona preamble, carries `board_record_verdict` inline, and NEVER renders "Work the task to completion". **RED on the pre-fix tree** (run 2026-12-16 23:56Z: three assertion legs red — "must keep the persona preamble", "must carry the pinned verdict-channel charter", "must NOT render the implementer loop" — the failure output itself shows the incident shape, the worker charter for a StageInReview claim), GREEN post-fix.
- `TestBoardSpawner_A8DegradeWrapupCarriesWrapupCharter` — the wrapup lane carries `DefaultWrapUpReviewerRoleSystemPrompt` ("aggregate diff") inline; red pre-fix, green post-fix.
- `TestBoardSpawner_A8DegradeImplementerLaneStaysWorkerCharter` — the implementer lane's degrade byte-identical (no preamble, the implementer loop, `-np`); green pre- AND post-fix (the unchanged-behavior pin).
- `TestBoardSpawner_A8DegradeIsOneShot`, `TestBoardSpawner_OtherErrorCodesKeepTheFailureContract`, `TestBoardSpawnRequestPersonalessRetry_Shape` — unchanged contracts, green.
- The handoff-level chain (autoAssignReviewer=true → the reviewer claim minted + the persona-bearing spawn fired, no orchestrator action) stays pinned by the existing integration suite: `TestPersona_FlippedDefaultFiresReviewerPersona` (the legacy composition), `TestPersona_StageEntryClaimsThenSpawns` (the explicit map). The dispatch-charter leg is pinned app-layer because the integration harness's fake spawner records claims, not charters — the layers compose to the full chain.

## Verification

- `go build ./...` clean; `go vet ./api/internal/app/ ./pkg/board/` clean; `go vet -tags integration` both packages clean.
- `go test ./api/internal/app/ -count=1` FULL suite green (49.6s) — the charter shape pins (`TestCharterPrompt_*`), the model-refusal family, the origin/runid family all intact.
- `go test ./pkg/board/ -count=1` FULL unit suite green (0.49s).
- The `TestPersonaConfigStaysRoleOnly` reflection guard is unaffected: `PersonaCharterInline` rides `Claim`, not `PersonaConfig` (the role-only ruling's field-set pin is untouched).
- The PG integration suite (BoardSuite) compiles (`go vet -tags integration`) and skips locally (no PostgreSQL in the sandbox) — runs in CI.
- Live A/B on the fleet: the probe reproduction showed the pre-fix charter (worker arm) — the post-fix charter render is pinned by the spawner tests and verified in the throwaway render capture (persona preamble + inline verdict charter + no agent key + `-np` RunID).

## Not done / handed off

- The implementer lane's persona loss on pi (every implementer spawn also A8s and degrades to the worker charter) is FUNCTIONAL (the charter carries the full task body + working loop) and OUT OF SCOPE here — recorded as the adjacent finding; a future story may extend `PersonaCharterInline` to carry the implementer persona's role prose.
- The dispatch-count nicety (agentd answering a typed "no-registry" verdict so the spawner could skip the refused first dispatch) — the double-dispatch is cheap and pre-existing; not this story's scope.
- The three live in_review rows in `prj-heavy-mint-pearls` converge through the ordinary machinery post-deploy (the ladder re-arms them; the next re-arm's dispatch carries the reviewer charter).
- Deploy is the release lane's; the fix ships with the next release train.
