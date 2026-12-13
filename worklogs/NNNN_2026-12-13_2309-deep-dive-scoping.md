# Worklog: #2309 deep dive & scoping — cross-workspace board visibility & adoption (design 0078)

**Date:** 2026-12-13
**Session:** tsk-punctual-flatboat-refrains (board project prj-sober-cyclone-triumphs), worktree /workspace/wt-2309-deepdive on feat/2309-deepdive (from origin/main @ 0d575da0d)
**Status:** Complete — VERDICT: BUILDABLE WITH CONSTRAINTS; design 0078 landed; the three gated implementation stories patched

---

## Objective

The #2309 deep-dive story: answer the issue's eight questions with code evidence, decide buildability, land the
design doc, and patch the three gated implementation stories (listflag / adoption / parity) into final shape —
or delete them if not buildable. Design only: no production code changes.

## Work Completed

### The evidence sweep (all eight questions answered in design/0078 §1–§8, each with file:line refs)

1. **Storage (§1):** `projects.target_workspace_id` (migration 000036:16, FK :31–35, NO ON DELETE action);
   workspaces SOFT-delete (`deleted_at`, 000001:676) via `DeleteWorkspace` → CRD delete → `markDeleted`
   (workspace_service.go:850-874) → `MarkWorkspaceDeleted` (database.go:651-690) — one UPDATE, **no board rows
   touched, no un-delete path anywhere**. The operator report CONFIRMED: orphans exist as projects pointing at
   soft-deleted workspace rows, FK satisfied forever, owner-keyed reads the only reach. **No migration needed.**
2. **Listing scope (§2):** measured the surface map — the agent seam (MCP `board_list` → pod-automation REST →
   `resolveProjectInWorkspace`, reads.go:1175-1191) is WORKSPACE-scoped; the user REST `/me/projects`
   (reads.go:393-408), the UI (BoardPage.tsx:158), and the external MCP (`pkg/mcp/board_tools.go:76`) are
   ALREADY user-scoped. **The issue's premise is stale for REST/UI** — corrected in the design; orphans already
   render there, unmarked. Flag lands as `scope: "workspace" | "user"` on a NEW agent-seam tool
   `board_list_projects` (name converges with the external surface's existing verb).
3. **Existence + TOCTOU (§3):** existence = the `workspaces` DB row (`deleted_at`); suspended ≠ deleted (CRD
   phase, the SuspendSource consult freezes claims — suspend.go:86-96). Adoption tx locks project row + source
   workspace row (`FOR UPDATE`) — atomic against `MarkWorkspaceDeleted`, the only `deleted_at` writer; deletion
   is one-way, so the locked "deleted" reading cannot flip live.
4. **#1747 amendment (§4):** enforcement grep-complete — `requireAgentWorkspaceTarget` (service.go:437-448),
   `requireManagerAction` (:427-435), `UpdateProject` retarget branch (:619-627). **FINDING (the C1 loophole):
   the user REST surface retargets LIVE projects cross-workspace TODAY** (any owned target, no `deleted_at`
   filter) — broader than the ruling's spirit. The amendment: adoption is the single legal retarget path,
   orphan-only; the user-surface retarget branch is closed in the same change. New verb `board_adopt_project`
   (dedicated audit action `adopt_project` with from/to payload; body-borne payload — no validate_file op).
5. **Ownership (§5):** adoption resolves through `store.resolveProject(actor.UserID, …)` — foreign orphans are
   plain-404 INVISIBLE (never disclosed); the `scope:"user"` query's first predicate is `user_id = $actor`
   (SA/JWT-derived, never client-supplied).
6. **Engine interactions (§6):** `eligibleProjectsSQL` keys on `target_workspace_id` (engine.go:37-56) — a
   rebind alone re-homes the project into the adopting workspace's pool/slots/cap/cooldowns; zero engine
   changes. In-flight state PROVEN transient: deletion touches no board rows, workers die with the pod, the
   GLOBAL reconciler lapses expired claims (reconciler.go:1062, no workspace predicate). Adoption refuses
   UNexpired claims (GuardClaimLive), force-clears EXPIRED ones (attempts preserved, no failure overlay).
   Subscriptions (000065) are project-keyed — carried; dead subscribers swept by the existing sweep.
7. **Config provenance (§7):** `board_project_config_overrides` keyed by project_id (000042:60-76) — carries
   verbatim; user-tier defaults keyed by user_id — identical. Carry EVERYTHING, reset NOTHING (consistent with
   design 0077 §1.6's resolved-config-with-source vocabulary).
8. **Parity (§8):** per-surface change table with pin locations; `TestOpenAPIRouterContract` row + parity-matrix
   row (`board_parity_test.go`) are the drift gates; TLA+ `SprintBoard.tla` (217 lines) has ZERO
   workspace/binding vocabulary — no modeling impact, scoped out with rationale.

### Deliverables landed

- `design/0078_2026-12-13_cross-workspace-board-visibility-adoption.md` — VERDICT §0 (BUILDABLE WITH
  CONSTRAINTS, C1–C4), the eight answered questions, flag + tool shapes, the adoption transaction, the audit
  model, the #1747 amendment text (§11), the test plan mapping all nine issue pins to concrete test homes (§9),
  and the story split (§12). 0078 because 0077 is taken by the sibling #2307 design lane (wt-2307-design, in
  review).
- The three gated stories patched via board_update_story (charters now carry exact files, signatures, guard
  vocabularies, pin locations, and the worktree-discipline text preserved).
- COORDINATE.md claim row added (file-disjoint from the #2307 lanes: design/0078 + this worklog only).

## Assumptions (Rule 7 — stated, validated)

| Assumption | Validation |
|---|---|
| Workspace rows survive deletion (soft delete), so no FK violation ever fires on workspace deletion | `MarkWorkspaceDeleted` = `UPDATE … SET deleted_at` (database.go:651-690); no `DELETE FROM workspaces` exists in api/ (grep) |
| No resurrection path for `deleted_at` | grep across api/: the only writer is the one-way UPDATE; no restore/undelete function |
| The reconciler lapses expired claims regardless of workspace state | reconciler.go:1062 lapse predicate has no workspace join/filter; Sweep is watermark-global |
| The user REST surface already lists cross-workspace (incl. orphans) | `ListProjects` = `WHERE user_id=$1` (reads.go:393-408); BoardPage consumes it directly (BoardPage.tsx:158) |
| No agent-seam `board_list_projects` exists today | cmd/workspace-agentd/mcp_server.go boardManagerTools name inventory (156-430) + the allowlist (~1443-1470) |
| TLA+ model has no workspace dimension | grep over spec/tla/SprintBoard.tla: zero `workspace` hits; 217 lines model tasks/stages/claims |

## Verification

- Design-doc evidence re-checked line-by-line against the worktree at 0d575da0d (every file:line in §1–§8 read
  in context; the table's quotes taken verbatim).
- No production code touched (git diff = design doc + worklog + COORDINATE.md only) — the story's charter
  prefers none for a scoping lane.
- Board work: the three gated stories patched (their PROVISIONAL descriptions replaced with the concrete
  designs; worktree-discipline text preserved verbatim in each).

## Follow-ups (owned by the gated stories, not this one)

- listflag (tsk-gilded-yacht-hauls): §2 implementation + pins 1–3.
- adoption (tsk-atomic-magnet-rambles): §3–§7 implementation + pins 4–7, 9 (includes the C1 retarget closure —
  a behavior change on the user REST surface, CHANGELOG'd).
- parity (tsk-crimson-larkspur-rockets): §8 parity row + OpenAPI/SDK/docs + the §11 amendment text + pin 8.
