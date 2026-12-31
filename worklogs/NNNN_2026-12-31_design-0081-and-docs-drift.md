# Worklog: Design 0081 committed, design numbering index, TLA README and README-LLM drift

**Date:** 2026-12-31
**Session:** Board task tsk-skilled-trinket-folds (weekly code dive 2026-12-31, F9: docs drift)
**Status:** Complete

---

## Objective

Fix four doc-drift findings: design 0081 was cited but not in the repo, design numbers were
duplicated or missing, the TLA README table left out two lane models, and README-LLM cited a
migration that doesn't exist.

---

## Work Completed

- **`design/0081_2026-12-27_server-authoritative-turn-lifecycle.md`** (new). This is design
  0081 put together from the record: PR #2560's body, `TurnLifecycle.tla`'s header and its
  README section, and worklogs 1502/1503/1504/1516/1533/1554/1568. It keeps the cited section
  ids (§3A/§3B/§3C), the invariant ids (I-A1, I-A2, I-B1, I-C1, L-C2), the mechanisms C1–C5
  and PR-1 to PR-5, and adds the A1–A3, W1/W2 and #2596 amendments. A provenance note says
  what it was put together from. `TurnLifecycle.tla`'s header and the README section now give
  the path.
- **`design/README.md`** (new): the numbering rule (the `NNNN_` bot only renumbers worklogs),
  the four numbers used twice (0047, 0052, 0060, 0076) with the date that tells each pair
  apart, and the 0081 note.
- **`NNNN_2026-12-27_explicit-workspace-limits.md` → `0083_…`**, with every citation in
  code comments, helm, docs and README-LLM updated (worklogs left as history).
  `0047-org-platform-image-prebuild.md` (undated, nothing cites it) → `0047_2026-08-06_…`.
- **`spec/tla/README.md`:** a title and intro that no longer say "three core mechanisms",
  table rows and run lines for `FailureAccounting.tla` and `WorkspaceLifecycle.tla`, and a
  stale `worklogs/NNNN_…` pointer fixed to 1573.
- **README-LLM.md** (and `docs/contributing/docs-maintenance.md`): `org_sso_configs` is in
  `000001_initial_schema.up.sql`, not `000038_org_sso_configs.up.sql`.

## Key Decisions

- **The duplicate numbers are indexed, not renumbered.** Code and notes cite both twins as
  "design 0052" (and so on), so renumbering one would silently re-point those citations.
- **0083 for the explicit-limits note:** the next free number. No open PR adds a design 0083.

## Tests Run

- `go test ./spec/tla/...`: ok (the README bounds contract still holds).

## Files Modified

- `design/0081_…` (new), `design/README.md` (new), `design/0083_…` (renamed), `design/0047_2026-08-06_…` (renamed)
- `spec/tla/README.md`, `spec/tla/TurnLifecycle.tla` (a header comment)
- `README-LLM.md`, `docs/contributing/docs-maintenance.md`, `docs/operator/workspace-sizing.md`
- comment-only citation updates in `api/`, `controller/`, `pkg/`, `frontend/src/`, `helm/templates/`
