# Worklog: permission-tier positive-capability legs run on GitHub runners

**Date:** 2026-12-27
**Session:** Board task `tsk-ember-condor-greets` (coverage audit S3, gap 2; `test-audit/01-matrix.md` §3 row 10, §4 #2574).
**Status:** Complete (pending CI evidence linked from the PR)

## Problem

- `TestPermissionTier_LiveShellOutputCarveOut` skipped on every GitHub runner: the data-dir rules name the pod path (`/workspace/.local/opencode`), so it was gated on `/sandbox-runtime`.
- Every tier leg was deny-oriented. Nothing checked that the agent can still read the files the binary itself tells it to read, which is how #2574 shipped.

## Change

- `permissionRulesV2ForDataDir(extDir, dataDir)` (production file, unexported): the production render with every resource under the pod data dir rebased onto `dataDir`. At the pod path it is the identity (unit-pinned, plus "only data-dir rules change, order preserved").
- Harness: `StartIntegrationServerWith(IntegrationBoot{DataDir, WorkDir})` so a leg mirrors the pod layout: project root R, `XDG_DATA_HOME=R/.local`, data dir `R/.local/opencode` inside the project.
- `TestPermissionTier_LiveShellOutputCarveOut`: gate removed; runs on the synthetic layout. `tierProductionRulesAt` fails the leg if the rebase did not land (no vacuous pass).
- `TestPermissionTier_AgentCanReadEverythingBinaryTellsItTo` (new): a scripted mock model reads the path out of the binary's own tool result, then `cat`/`tail`/`grep -c` it via the shell tool:
  - background shell output (`background:true` → "Output is streaming to: <data>/shell/<project>/sh_*.out");
  - truncated shell output (`seq 1 60000` → "full output saved to …");
  - truncated tool output (webfetch of a 6000-line local page → `<data>/tool-output/tool_*`);
  - negative twin: `auth.json` / `opencode.db` probes in the same data dir stay denied.
- `ci.yml` permission-tier step: `-v | tee`, then fails unless both legs print `--- PASS:`.

## Evidence

- Local, pinned 2.5.1: both legs PASS (carve-out 8s; self-path legs 12.6s).
- Observed 2.5.1 facts: the shell tool is named `shell` (a `bash` call is repaired with a `<tool-repair>` notice); `grep` caps at 100 matches and never reaches the tool-output truncation; webfetch does.
