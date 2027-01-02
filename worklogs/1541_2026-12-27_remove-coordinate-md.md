# Worklog: remove COORDINATE.md

**Date:** 2026-12-27
**Story:** tsk-redolent-abbey-hovers
**Branch:** chore/remove-coordinate-md

## Why

Owner ruling (2026-12-27): "Remove coordinate.md and all references to it.
We no longer need it." The root `COORDINATE.md` (~889 KB) was a hand-kept
file-claim ledger. The task board (stage, claim and evidence per story),
worklogs and CHANGELOG already cover what it recorded. No replacement
ledger was added.

## Changes

- `git rm COORDINATE.md`.
- `pkg/repolint/merge_conflict_markers.go`: the ledger targets are now
  `CHANGELOG.md` plus `worklogs/*.md`. The report text and comments no
  longer name the file. The CHANGELOG check is unchanged.
- `pkg/repolint/merge_conflict_markers_test.go`: fixtures that wrote
  `COORDINATE.md` now write worklog files. The six-violation count (two
  ledgers × open/sep/close) and the orphan-close pin still hold.
- `pkg/repolint/changelog_duplicate_headers.go`, `cmd/repolint/main.go`:
  comments reworded.
- `README-LLM.md` (coordination channel): the file-claim mention now
  points at the task board.
- `design/0067…`, `design/0077…`: the COORDINATE.md mentions were reworded.
- `api/internal/app/board_review_charter_test.go`,
  `pkg/board/depose_integration_test.go`: the fixture state string
  "CHANGELOG, COORDINATE row" was changed to "CHANGELOG entry".

No `.githooks`, Makefile, CI workflow, PR template or role/charter prompt
read, wrote or mentioned the file. The grep found nothing there.

## Intentionally untouched (historical records)

- Released `CHANGELOG.md` sections (mentions at old release entries).
- Existing `worklogs/*.md`, both numbered and the not-yet-numbered
  `NNNN_*` records of earlier, finished lanes.
- `design/archive/**`, `reports/evidence/**`, `reports/audits/simplification-roadmap.md`.

## Verification

- `git grep -n 'COORDINATE\.md'` outside `worklogs/`, `design/archive/` and
  `reports/evidence/` finds one line: CHANGELOG.md:1805, in the released
  `[0.44.50]` section, left as history.
- `go build ./...`, `go test ./pkg/repolint/...` and
  `go test ./api/internal/app -run TestCharterPrompt` pass.
  `go vet -tags integration ./pkg/board` is clean.
- `make repolint` passes on the tree without the file: "all checks passed".
- The `.githooks/pre-commit` hook ran in full on this commit and passed
  (repolint, gofmt, goimports, golangci-lint).
