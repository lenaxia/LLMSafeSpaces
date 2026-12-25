# Worklog: refresh_workspace — the re-drive verification round (inherited salvage verified; nothing to redo)

- **Date:** 2026-12-25
- **Story:** tsk-rugged-porcupine-seizes (project prj-crimson-radar-endures, epic "Workspace lifecycle resilience")
- **Scope:** verification-only re-drive — NO production change (the feature shipped in PR #2289, merged 2026-12-12); this round re-ran the gates at current main and dispositioned the inherited salvage pointer
- **Status:** DONE — all five acceptance criteria verified MET at the re-drive tip (origin/main 760aadc89); the story moves to in_review on this evidence. Prior attempt's failure was the stage write, not the work.

- **Design gist (unchanged, the implementation round's):** https://paste.thekao.cloud/mike/c715378bc4494edabc27cf7c002320ee
- **Evidence PR:** https://github.com/lenaxia/LLMSafeSpaces/pull/2289 (MERGED 2026-12-12T03:56Z, AI review APPROVED round 1; this docs-only PR records the re-drive)

## The inherited salvage pointer was sibling-lane data — verified, not trusted

The row's salvage blob named branch `fix/2470-user-session-registration`, PR 2518, head 248c9ebbde24, "exhaustion-salvage: inherit and verify, do not restart." Verified first-hand before inheriting anything:

- PR 2518's title/body are the #2470 user-session-registration story ("Refs #2470 + #2469" — the session-mint registration lane); it contains NOTHING of refresh_workspace. It is a different lane's OPEN PR from a different head branch.
- This story's actual work was found IN main: merge commit 13f8c31ec "feat(agentd,api): refresh_workspace — the self-scoped MCP tool (tsk-rugged-porcupine-seizes) (#2289)", `git merge-base --is-ancestor 13f8c31ec HEAD` → rc 0 (merged), PR #2289 state MERGED (2026-12-12T03:56:12Z) from THIS story's own branch `feat/refresh-workspace-tool`.
- The implementation round's records all landed: worklog `1377_2026-12-12_refresh-workspace-self-scoped-tool.md` (review APPROVED round 1, round-0 findings remediated + reviewer-verified), COORDINATE.md row 139, the design gist.

Conclusion: the salvage pointer's fields were contaminated with the sibling lane's deposition data (both lanes were in-flight on the same pod). "Inherit and verify" resolved to: the verified state is COMPLETE — nothing to inherit, nothing to redo. The pointer is recorded here so no future worker re-inherits the wrong lane.

## HEAD carries more than the merge — the #2420 item-6 evolution is in

The merged tree's `refresh_workspace.go` is not merely PR #2289's snapshot: #2420's item 6 (the refresh turn-cut's resume-replay, worklog 1457, PR #2427) extended it — the decision-time pending-turn hint capture (`capturePendingTurnHint`, the bounded transcript walk), the hint riding the atomic arm+marker cycle, and the boot-time resume-replay that makes the receipt's Resume text TRUE (TestPin_RR_ReceiptResumeText_Kept holds the agreement). The story's "#2222's turn-resume re-drives an interrupted turn" promise is now kept by construction — the exact over-promise the #2420 evidence caught is fixed in the same file this story owns.

## The criteria walk (every criterion → its pin + today's evidence)

| Criterion | Where it lives | Today's gate |
|---|---|---|
| Tool in the MCP catalog; args admit NO workspace-addressing field | mcp_server.go:565 entry (schema = exactly `reason`); dispatch strict-args refusal (refresh_workspace.go `refuseWorkspaceAddressingArgs` — 10 spellings, UNCONDITIONAL, not rollout-guarded) | `TestMCPRefreshWorkspace_CatalogSchemaNoWorkspaceField` + `TestMCPRefreshWorkspace_IdentityFieldRefusal` (10 subtests) PASS |
| The internal request carries exactly the pod's own WORKSPACE_ID | `fireWorkspaceRefresh` body = {workspaceID (pod env), reason}; API `resolve()` re-derives from the SA principal, 403 mismatch | `TestMCPRefreshWorkspace_ReceiptBeforeFireAndStructuralScope` asserts the fake-API request's `workspaceID` == the pod's own and no other identity spelling on the wire; handler `TestPodAutomationWorkspaceRefresh_IdentityMismatchForbidden` PASS |
| Receipt-then-fire, ~45s grace, idempotent replay in grace | receipt composed and returned before the goroutine can fire; grace default 45s (`LLMSAFESPACES_REFRESH_WORKSPACE_GRACE_MS` test override; strict parse — garbage falls back, never shortens the guarantee) | ordering pin PASS (0 requests at t and t+250ms, exactly 1 after the grace); `TestMCPRefreshWorkspace_IdempotentReplayInGrace` PASS (original receipt byte-for-byte, marker mtime untouched, ONE request total) |
| Reason ≥16 chars lands in the typed restart marker | floor 16 / cap 512 at the tool; `RestartReasonAgentRefresh` typed enum + `AgentReason` field, written to BOTH planes (pod-local + the PVC twin the nudge reads) at DECISION time, once per armed cycle | `TestMCPRefreshWorkspace_MarkerCarriesTypedReason` + `TestMCPRefreshWorkspace_ReasonFloorAndCap` + `TestPin_RR_ReplayMarker_AtDecisionTime` PASS |
| Born-red pins; suites green; worklog + gist; PR review APPROVED | born-red + mutation-verified at implementation time (recorded in worklog 1377's TDD table); PR #2289 APPROVED (round 1) and MERGED; gist unchanged | Re-run at HEAD this round: agentd pin family 10/10 fns PASS, handler family 10/10 PASS, app wiring 2/2 PASS (`TestPodAutomationHandler_RefresherWired`, `TestPodAutomationRefresherWiredInAppSource`), router OpenAPI contract PASS; `go build` + `go vet` (agentd, handlers, app, server) clean |

## The pin-gate re-check (the story's explicit ask, re-verified this round)

The implementation adds ZERO verbs to `agent.Adapter` / `AgentClient` — no `pkg/agent/opencode`, no SDK/`pkg/mcp` change; the fire is a direct SA-token POST (the `rename_workspace` precedent) and the API leg is one route + one delegation to the existing `RefreshWorkspaceCompute`. Both gate interfaces untouched; no gate rows owed. (The implementation round verified by file inventory; this round re-verified the same on HEAD — the only files this story owns are the agentd tool family, the handler, the route row, the app wiring, and the docs.)

## Validation (this round, origin/main 760aadc89)

The re-drive rebased over the interleaved main commits (b8544d7fa → 760aadc89: docs/board lanes and the worklog renumber; the story's packages — cmd/workspace-agentd, api/internal — untouched between the two tips, verified by the range diff) and the pin battery re-run green at the tip:

- `go build ./cmd/workspace-agentd/` — green.
- `go vet ./cmd/workspace-agentd/ ./api/internal/handlers/ ./api/internal/app/ ./api/internal/server/` — clean.
- Scoped pin batteries (all `-count=1`): agentd `TestMCPRefreshWorkspace*|TestRefreshWorkspaceGrace|TestPin_RR_*` ok 2.6s; handlers `TestPodAutomationWorkspaceRefresh*` ok; app wiring pair ok; server `TestOpenAPIRouterContract` ok.
- Sandbox note: the default GOCACHE/GOTMPDIR (/sandbox-cache) went ENOSPC mid-build; the workspace-local pre-created caches (GOCACHE=/workspace/.gocache GOTMPDIR=/workspace/.gotmp) carried the runs — recorded so the next worker does not misread the ENOSPC as a build failure.
- Sandbox note 2: a platform infra event mid-round removed+restored this worktree (the uncommitted COORDINATE row edit was lost with it and re-derived; the worklog file survived untracked). Nothing pushed was affected — the round had nothing pushed at event time.

## Honest boundaries

- No production/fleet refresh was fired from the sandbox (never fire the tool for real here — the receipt-then-fire machinery's live behavior is pinned by the fake-API tests and was CI-verified at merge).
- The full agentd package battery was NOT re-run end-to-end this round (the sandbox's known 600s-timeout class, recorded in worklog 1377 with the identical-on-pristine-main disposition); the scoped families cover every pin this story owns, and CI has run the full suite on every PR since.
- This PR is docs-only (this worklog + the COORDINATE row update); the code evidence is PR #2289's merged diff.
