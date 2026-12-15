# Worklog: the README front door — #2305 Phase 0 (the capstone)

**Date:** 2026-12-13
**Session:** tsk-spherical-okra-paints / issue #2305 (Phase 0 — the funnel capstone)
**Status:** Complete (branch `docs/2305-readme-front-door` off `origin/main` @ de1ad63be)

---

## Objective

Issue #2305 Phase 0: rework README.md so the first rendered screen converts a curious browser into a runner. The README opened with an ASCII architecture diagram — right content for someone who already cares, invisible to a browser. This story consumes the two sibling deliverables (the `docs/assets/` GIF + stills; `make demo`) and reworks the front door.

## Assumptions — stated, then validated (Rule 7)

| # | Assumption | Validation |
|---|-----------|------------|
| 1 | Sibling deliverables are on main: `docs/assets/demo.gif` + 3 stills, `make demo`/`demo-teardown` targets, `local/demo.sh` | Verified post-rebase: `ls docs/assets/` (demo.gif 3.7 MB + demo-chat/suspended/resumed.png + manifest README); Makefile lines 235–253; demo.sh read in full |
| 2 | The demo prints a browser URL of `http://localhost:3000` (DEMO_FRONTEND_PORT default) and needs docker/kind/kubectl/helm/curl/python3; without `LLM_*` env the chat + persistence beats are skipped LOUDLY | Read `local/demo.sh` Phase 0 check list, Phase 4 heredoc (`Browser URL: http://localhost:${DEMO_FRONTEND_PORT}`), and the Phase 2 warn paths |
| 3 | Direct-to-Zen is the default inference path (pods call `https://opencode.ai/zen/v1` with opencode's built-in `public` anonymous key; no relay config; chart default) | Verified against the pre-rework README's Inference Relay section (the fact is orchestrator-validated; the text preserved) |
| 4 | Suspend deletes the pod, retains the PVC; resume reattaches; session history in `/workspace/.local/opencode` survives; ~13–19 s cold resume measured on the S5 kind suite | Pre-rework README + README-LLM (§ Project Overview + Workspace lifecycle); the behavior is pinned by `local/test.sh` step 8 |
| 5 | License: AGPL-3.0-or-later; commercial contact `safespace@47north.lat`; §13 is "Remote Network Interaction" | Read LICENSE (header + §13 title at line 540) and NOTICE (commercial block); docs/index.md:51 mirror confirmed |
| 6 | Docs site live: `/`, `/getting-started/quickstart/`, `/operator/installation/`, `/operator/security/` | curl each → 200 |
| 7 | Comparison-table competitor claims verifiable: E2B = "open-source infrastructure ... run AI-generated code in secure isolated sandboxes in the cloud" (repo Apache-2.0 per GitHub API), sandboxes timeout-bounded ("up to 24 hours (Pro) or 1 hour (Hobby)", pause/resume preserves full state "until you kill it, or until a paused retention you set runs out"); Daytona = "spinning up in under 90 ms", "stateful environment snapshots", OSS repo no longer maintained since June 2026 (moved to a private codebase) | curl e2b.dev/docs/sandbox/overview (lifecycle page), raw README of e2b-dev/E2B + api.github.com license probe, raw README of daytonaio/daytona (the June-2026 unmaintained notice is verbatim in it) |
| 8 | opencode server docs URL | curl https://opencode.ai/docs/server/ → 200 |
| 9 | Demo GIF usage rules (what's real/stubbed) | Read docs/assets/README.md; the caption carries the one-sentence honesty note and links the manifest |

## The rework (one content file: README.md)

**Above the fold** (pitch → license line → GIF → quickstart, no architecture diagram):

1. One-sentence pitch leading with the differentiator — "Agents need a home, not a sandbox." — naming the ephemeral-sandbox contrast (E2B, Daytona, managed runtimes) and the persistence thesis (suspend deletes the pod and keeps the PVC; resume brings the pod back with session history intact).
2. `docs/assets/demo.gif` embedded with a caption that names the ~21 s loop and the what's-real honesty note (link to the sibling manifest).
3. Three-command quickstart (clone → `make demo` → open the printed URL) with the Docker+kind prerequisites note, the no-LLM-credentials loud-skip warning, and links to the docs site + getting-started + installation pages.
4. License front-and-center: an AGPL line linking `#license-faq` (per #2305 it is the #1 question in every launch thread).

**Below the fold** (restructured, nothing depth-y deleted):

5. "Why a home, not a sandbox" — the differentiator expanded (what the ephemeral pattern is right for, what a working agent needs), grounded in the verified platform facts (persistence, your cluster, isolation, secret store, BYO model, MCP/REST/SDK surfaces).
6. "Comparison — when is a disposable sandbox the right answer?" — the honest table (LLMSafeSpaces / E2B / Daytona / managed agent runtimes) with a "When to use theirs" row and a plain-what-they-do-better paragraph. Every competitor cell carries the public-docs wording (claims in quotes are theirs) with the as-of date stated.
7. Architecture diagram + CRDs + Lifecycle kept. The diagram's stale `- Patch-part filtering (?verbose=true to keep)` bullet REMOVED (drift — see FINDING below). The CRD table's `InferenceRelay` row now says experimental/not-for-production and links Appendix A.
8. NEW "Inference" subsection under Lifecycle: bind-a-provider-credential + direct-to-Zen default are the two first-class paths; the relay fleet is pointed at Appendix A in one line.
9. REST API section kept wholesale EXCEPT: the "Relay Fleet (admin)" endpoint table moved into Appendix A, and the stale `#### ?verbose=true flag` subsection REMOVED (drift — see FINDING).
10. Old "## Quickstart" (the 6-step curl walkthrough) renamed "## REST API walkthrough" so the top-of-page quickstart is unambiguous.
11. Repository Layout / Development / Security kept (relay-router/relay-proxy entries marked experimental; test.sh comment's stale "patch-part stripping checks" corrected to "session-history persistence checks").
12. "## License FAQ" (replaces the two-paragraph License section): the license statement + §13 explained in one paragraph, then 5 Q&As — (1) internal/self-hosted use, (2) running a modified copy (§13 network-service source duty), (3) SaaS-style exposure, (4) workspaces' content is your data (the AGPL covers the code, not workspace contents), (5) proprietary derivatives vs API-boundary integration + the commercial-license path (`safespace@47north.lat`). A not-legal-advice note anchors the summary's authority to LICENSE.
13. "## Appendix A: Inference Relay (experimental)" — a bolded experimental/not-for-production banner, the direct-to-Zen default restated first, then the Epic 42 fleet narrative, the Epic 60 Cloudflare-Worker removal note, the design pointers, and the relocated Relay Fleet (admin) endpoint table.

## FINDING — pre-existing README drift, corrected in passing (Rule 5)

The pre-rework README documented a `?verbose=true` patch-part-filtering flag (a diagram bullet + a dedicated subsection). The feature does not exist in the codebase: `grep -rn "verbose" api/internal/handlers/ api/internal/server/ pkg/types/` (non-test) finds nothing, and README-LLM records the removal — "The patch-stripping behavior was already gone before the epic (removed 2026-05-26, `3c0b1d52`); US-65.5 deleted its last artifact (the stale `proxy_filter_test.go`)". The stale documentation was removed as part of the restructure; the Development section's e2e comment that still promised "patch-part stripping checks" was corrected to what test.sh actually checks (session-history persistence). No behavior change — documentation-only correction of pre-existing drift.

## Validation

- Content facts: every claim traceable to LICENSE/NOTICE (license + commercial contact + §13 title), README-LLM (persistence timing, MCP, patch-strip removal), local/demo.sh + Makefile (demo contract), docs/assets/README.md (GIF provenance), live curl checks (docs site URLs, opencode docs), and the competitors' public docs (E2B lifecycle page + GitHub license API; Daytona README verbatim notice) — listed in the assumptions table above.
- `make fmt-check` green (documentation-only change; run before push).
- `make repolint` green (worklog naming, migration numbering, CRD drift checks).
- Link hygiene: every in-repo relative link (LICENSE, NOTICE, docs/assets/*) and every docs-site URL verified 200; heading anchors checked against GitHub slug rules (`#license-faq`, `#appendix-a-inference-relay-experimental`, `#comparison-when-is-a-disposable-sandbox-the-right-answer`).

## Review round 0 (CHANGES_REQUESTED → fixed, 1 finding)

- **`readme-md-42-docs-truth`**: the comparison-table intro stated the as-of date as "(November 2026)" while the validation record (this worklog's assumption 7, the PR body) dates the competitor-doc checks to 2026-12-13/15 — no November artifact exists in-repo. Correct — the checks ran on 2026-12-15; the month was a drafting slip. Fixed: "(November 2026" → "(December 2026" at README.md:42. The reviewer independently re-verified every quoted competitor cell verbatim on 2026-12-15 (E2B lifecycle sentences, Daytona "under 90ms"/"unlimited persistence"/June-2026 notice, the repo `archived: true` via GitHub API) — the claims themselves needed no change.

## Review round 1 — APPROVED

Head `cc3f132f4`: all CI green (docs-only path gate correctly skipped the heavy Go suites; Lint, Gitleaks, Trivy, govulncheck, review job pass). AI reviewer verdict **APPROVED** (2026-12-15T17:23:49Z): round 0's finding verified fixed at this head; coverage re-traced the load-bearing claims against docs/assets/README.md, local/demo.sh, local/test.sh, Makefile, LICENSE (§13), NOTICE, README-LLM.md (including the File-Attachments anchor at line 2049), and re-ran the `verbose` grep that grounds the drift FINDING. NEVER self-merged — the merge and the repo metadata (description + topics) are the orchestrator's (session `surging-lavender-feels`).

## Retry round (2026-12-15/16) — the delivery-loss recovery, no rework needed

The prior attempt completed rounds 0–1 and died to a first-turn empty (the delivery-loss class) before its wrap-up reached the board; the retry (this session) verified rather than redid. The work was already complete at head cc3f132f4; origin/main had moved by 2 commits (the repolint worklog-numbering chore `a5395f6a8`, the S8-3 test-scoping commit `cc9403689` for a sibling story), so per the task directive the branch was rebased: `git rebase origin/main` replayed the 4 commits cleanly (README/CHANGELOG/COORDINATE do not touch those areas; the sibling demo assets were already in the base). `make fmt-check` green on the rebased tree. The rebased branch was pushed with `--force-with-lease` (41283448b → 0ee76ce67) using the agentic-actor-coder App installation token (JWT → installation token; the ambient personal GH_TOKEN used for nothing). Post-push: `reviewDecision` stayed **APPROVED** (no dismissal), and CI re-ran green at the new head — runs 49641672165/49641672022/49641672898 (Lint, docs-only detect, Gitleaks, Trivy, govulncheck, review/review all pass; heavy suites correctly skipped by the docs-only gate). All six acceptance criteria re-verified against the README at 0ee76ce67 (above-fold pitch/GIF/quickstart/AGPL link with no diagram; 5-Q&A FAQ with the commercial path; Appendix A experimental banner with direct-to-Zen default; the comparison table with the "When to use theirs" row; README.md the only content file; PR body carrying description + topics). NEVER self-merged.

## Handoff — the adjudication packet (for the orchestrator)

- **PR URL:** https://github.com/lenaxia/LLMSafeSpaces/pull/2355 (branch `docs/2305-readme-front-door`, base main, `Refs #2305`)
- **Final diff summary:** README.md (the only content file) — above the fold: the pitch leading with "agents need a home, not a sandbox" (E2B/Daytona/managed-runtimes contrast + the PVC-persistence thesis), the embedded `docs/assets/demo.gif` with the what's-real caption, the 3-command quickstart (clone → `make demo` → open the printed URL) with Docker+kind prerequisites + the LLM-credentials loud-skip note + docs-site links, and the AGPL line linking the FAQ; below the fold: "Why a home" + the honest comparison table (E2B / Daytona / managed agent runtimes, "When to use theirs" row), architecture/CRDs/lifecycle/REST-API/walkthrough/Repository-Layout/Development/Security kept, new Inference subsection (direct-to-Zen default), InferenceRelay demoted to "Appendix A: Inference Relay (experimental)" with the relocated Relay Fleet (admin) table, License section expanded into a 5-Q&A FAQ with the commercial path. Plus the drift fix (stale `?verbose=true` documentation removed) and the process files (CHANGELOG `[Unreleased]` block, worklog, COORDINATE row).
- **Validated assumptions:** the worklog's 9-row assumptions table (each with its validation instrument); the reviewer independently re-verified the competitor quotes verbatim and re-traced every in-repo claim at the approved head.
- **Test evidence:** `make fmt-check` + `make repolint` green locally; CI green at cc3f132f4 (runs 49600533164/49600533075/49600533060 + the review job); docs-only path gate confirmed the heavy suites are correctly skipped; AI reviewer APPROVED (round 0's one docs-truth finding — the November→December as-of month — fixed, verified by the reviewer).
- **Residual concerns:** none blocking. Two notes for the orchestrator: (1) the repo description + topics in the PR body are PROPOSALS for the orchestrator to apply (#2305 gives the topics; the description is drafted to lead with the differentiator — tweak wording freely); (2) the pre-rework README's stale `?verbose=true` documentation was removed as drift — if any external consumer still sends the flag, it is now simply ignored by the API (it never existed at this head's code, per the grep + README-LLM record).

## PR

`docs/2305-readme-front-door` → main, `Refs #2305`. PR body carries (orchestrator-only metadata): the proposed one-line repo description and the topics list (`kubernetes`, `ai-agents`, `operator`, `self-hosted`, `opencode`, `sandbox`, `mcp`, `agent-runtime`). AI reviewer iteration to APPROVED; never self-merge — handed to the orchestrator (session `surging-lavender-feels`).
