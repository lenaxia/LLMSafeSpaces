# Worklog: pi session rows carry their model from the file scan

**Date:** 2026-12-07
**Session:** Story 1 of the pi-context-limit-parity board epic — fold the latest model switch into the persisted-file session scan so `session.Session.Model` is populated at zero attach cost.
**Status:** Complete (r2: dual-spelling fold added below)

## Follow-up (same claim, r2): the fold now takes BOTH spellings

The story text's literal record is `{"type":"model_switch","toModel":{"id":"glm-5.3","provider":"thekaocloud"}}`. The real fixtures (and session-format.md) carry the flat `model_change` spelling — but a reviewer, or any future transcript producer, may exercise the story's shape. The fold is now spelling-agnostic:

- `piEntry` decodes `toModel` (new `piModelRef{ID, Provider}` — 1:1 with `session.ModelRef`), so both shapes decode in the existing single pass.
- `scanSessionFile` folds `model_change` OR `model_switch`; `piEntry.modelSelection()` resolves the id+provider pair from whichever spelling the record carries (nested wins when present). Empty id remains malformed — skipped, never a clear. Last-in-append-order still wins, mixed spellings included.
- `translateEntry` is untouched (the transcript surface is unchanged; the story is the scan fold).
- New pins: `model_switch` mid-file after messages in a mixed-spelling file (last wins), malformed `toModel` with no id; contract-level — a `model_switch`/`toModel` transcript lists with its folded model while pi is DOWN at `len(ft.calls)==0`.

---

## Objective

Make `Adapter.ListSessions` (`pkg/agent/pi/adapter.go`) populate `session.Session.Model` (ProviderID + ID → `session.ModelRef{ID, Provider}`) from the `.jsonl` transcript scan, with ZERO child-process attaches and no new RPC — the substrate Story 2 (context_limit rendering in `session_metadata`) resolves against the catalog.

---

## Work Completed

### `sessionFileSummary.Model` — the scan fold (`pkg/agent/pi/sessionfile.go`)
- Added `Model *session.ModelRef` to `sessionFileSummary` (nil when the transcript never switched).
- `scanSessionFile` now folds every `model_change` entry inside the existing single pass, the same way `Title` folds session_info: the file is append-only, so a later entry overwrites — the LAST switch wins by construction.
- A `model_change` with an empty `modelId` is treated as malformed, not a selection: skipped, never clearing an earlier fold.

### `Adapter.ListSessions` wiring (`pkg/agent/pi/adapter.go`)
- After the existing title/created fold, the row gets `s.Model = &session.ModelRef{ID: sum.Model.ID, Provider: sum.Model.Provider}` — riding the SAME file scan, no child attach, no extra RPC (the seamclient hard-zero usage posture is deliberately untouched: real usage numbers would cost one attach per row; the model never does).
- Doc comment updated to say where the row model comes from.

### Vocabulary reconciliation (recorded here for the reviewer)
The story and the issue draft speak of `model_switch` records with a `toModel` object — that is the PLATFORM contract's vocabulary (`session.ModelSwitchMessage` carries `fromModel`/`toModel`). pi's on-disk record is `model_change` with FLAT `provider` + `modelId` fields:
- `/pi/docs/session-format.md` §ModelChangeEntry: `{"type":"model_change",...,"provider":"openai","modelId":"gpt-4o"}` — "Emitted when the user switches models mid-session. The latest entry is the selected model."
- Every real fixture under `/workspace/pi-sessions/` carries exactly that shape (verified: 8 files, 1–12 model_change records each, `provider:"thekaocloud"`, `modelId:"glm-5.3"`; no `model_switch` type, no `toModel` key anywhere).
- The seam already models it: `piEntry.Provider`/`piEntry.ModelID` decode it, `translateEntry` maps it to `ModelSwitchMessage(e.ID, nil, &session.ModelRef{ID: e.ModelID, Provider: e.Provider})` — the same id+provider pair this story folds.

### Tests
- `TestScanSessionFile_ModelFold` (sessionfile_test.go): single switch folded; no switch → nil Model; multiple switches → last wins; switch mid-file AFTER messages; malformed empty-modelId entry skipped.
- `TestScanSessionFile_RecordedArtifact`: pins the recorded testdata artifact's fold (`fixture`/`fixture-model`).
- `TestContract_ListSessions_ScansDirWhileDown`: extended — the rich artifact's TWO switches fold to the last (`fixture-model-2`), the plain fixture's single switch folds verbatim, all while pi is down.
- `TestContract_ListSessions_ModelFromScan_NoAttach` (new): a switchless transcript lists with nil Model; a switched one lists the fold; `len(ft.calls) == 0` asserts zero commands issued (zero attach / zero RPC), with pi down so an attach attempt would have failed the list outright.

---

## Key Decisions

- **Fold in append order (last wins), not active-branch-restricted.** pi's own docs state it flatly ("the latest entry is the selected model"; virtual-models.md: "resuming a session restores the virtual selection from its latest `model_change` entry"), the file is append-only, and `Title`'s session_info fold in the same scan already uses append-order-latest — matching that precedent keeps the summary fields uniform. The hand-branched edge case (a switch on an inactive branch) is out of scope and unobservable in the real fixtures.
- **Guard the fold on `e.ModelID != ""`.** A model_change without a modelId is malformed; folding it would mint a `Model{ID:""}` that every consumer would have to re-guard (the scan now guarantees non-empty, so ListSessions needs no nil-ID check).
- **Copy into a fresh `ModelRef` in ListSessions** (`&session.ModelRef{ID: ..., Provider: ...}`) rather than aliasing `sum.Model` — matches `sessionFromState`'s and the opencode seam's wiring posture.

---

## Blockers

None.

---

## Tests Run

- `go test ./pkg/agent/pi/... -count=1` → ok (all pi seam suites).
- `go test ./pkg/agent/... -count=1` → ok (pi, opencode, opencode/filediff, opencode/wire, agent, systemnotices).
- `go build ./...` → clean; `gofmt -l pkg/agent/pi/` → empty; `go vet ./pkg/agent/pi/` → clean.
- Targeted verbose run of the four new/extended tests → all PASS.

---

## Next Steps

- Story 2: decouple the limit from token evidence in `session_metadata` rendering (`cmd/workspace-agentd/mcp_tools.go`) — resolve `ModelInfo` whenever `s.Model != nil`; `context_limit` now has its input on every pi row.
- Optional follow-up: fold `agent_version` from the supervisor `--version` probe; join the state aggregator's live `contextUsed` cells for real `context_fill`.

---

## Files Modified

- `pkg/agent/pi/sessionfile.go` — `sessionFileSummary.Model` field + the scan fold.
- `pkg/agent/pi/adapter.go` — `ListSessions` model wiring + doc comment.
- `pkg/agent/pi/sessionfile_test.go` — `TestScanSessionFile_ModelFold`; recorded-artifact fold pin.
- `pkg/agent/pi/contract_test.go` — while-down model assertions; `TestContract_ListSessions_ModelFromScan_NoAttach`.
- `worklogs/NNNN_2026-12-07_pi-session-model-fold.md` — this entry.
