# Design notes

Cross-cutting and architectural design notes, one file each, named
`NNNN_YYYY-MM-DD_short-description.md`. Story- and epic-scoped docs live in
[`stories/`](stories/README.md), superseded v1 notes in `archive/v1/`, and spike evidence in
`evidence/`.

## Numbering

- `NNNN` is the next free number after the current maximum in this directory **and** among
  open PRs that add a design note. Pick it when you open the PR.
- The `NNNN_` sentinel that the post-merge bot renumbers applies to **`worklogs/` only**. The
  bot never touches `design/`, so a design file merged as `NNNN_…` stays unnumbered.
  `0083_2026-12-27_explicit-workspace-limits.md` merged that way and was numbered on
  2026-12-31.
- A design number is cited in code, specs and other notes ("design 0081 §3B"). Don't reuse
  one, even for a note that only exists in a PR or a thread. Once cited, a number belongs to
  that note (0081 below).

## Numbers used twice

Each of these numbers was taken by two notes. Both files keep their number, because code and
other notes cite both as "design NNNN". When you cite one, add the date or the slug.

| Number | Note (date, slug) | Subject |
|---|---|---|
| 0047 | `0047_2026-08-02_image-factory-contracts.md` | Image factory: contracts |
| 0047 | `0047_2026-08-06_org-platform-image-prebuild.md` | Org/platform-scoped image prebuild and org image restriction (renamed 2026-12-31 from the undated `0047-org-platform-image-prebuild.md`) |
| 0052 | `0052_2026-08-27_v2-inboard-delivery.md` | V2 inboard delivery: admit-and-return for the outbox |
| 0052 | `0052_2026-08-28_secret-delivery-consolidation.md` | Secret delivery consolidation: one builder, pull-based materialization |
| 0060 | `0060_2026-09-20_upload-control-socket-delivery.md` | Upload delivery in sidecar mode over the control socket |
| 0060 | `0060_2026-09-21_credential-plane-closure.md` | Credential-plane closure |
| 0076 | `0076_2026-12-09_board-entity-subscriptions.md` | Board-entity subscriptions |
| 0076 | `0076_2026-12-10_fleet-lifecycle.md` | Fleet lifecycle: terminal auto-archive, workspace admission, memory guard |

## Notes committed after the fact

| Number | Note | What happened |
|---|---|---|
| 0081 | `0081_2026-12-27_server-authoritative-turn-lifecycle.md` | Written in a cluster thread on 2026-12-27, implemented (PR-1 to PR-5) and model-checked (`spec/tla/TurnLifecycle.tla`), but not committed until 2026-12-31. Design 0082 skipped the number for that reason. |
