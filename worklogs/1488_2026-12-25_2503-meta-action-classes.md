# 2026-12-25 — the behavioral contract's meta-action classes enumerated: MA-1 edit-execution, MA-2 undo, MA-3 archive/delete, MA-4 clear (#2503)

Lane: issue #2503 (the meta-action enumeration lane — "does the behavioral harness verify edits, undo, compact and other meta actions?") · worktree `/workspace/wt-meta` · branch `docs/2503-meta-action-classes` off origin/main @ b8544d7fa · 2026-12-25

## The finding (the enumeration split the owner's question exposed)

The contract's vocabulary was built from the DELIVERY incident classes (§4.1) and completed for the RENDER plane (§2.10, #2480's G1) — the session's META-ACTIONS were never inventoried as a class family. The split: **compact COVERED** (B5 + its born-red battery), **model switch COVERED** (B2's L4 `model_switch` arm, #2404; RC-5), **restart COVERED** (B7's edges + the restart-mid-work leg) — **edits HALF-COVERED** (the render layer pinned via the toolInputMatrix + the #2318 lesson; the edit's EXECUTION behaviors unenumerated), **undo ABSENT**, **archive/delete/clear implemented but not behaviorally enumerated**. The streaming mist's pattern (#2480): the contract was built from the delivery incident classes; the meta-action execution classes were never inventoried.

## The harness-level investigation (FIRST, per the charter — everything below cites first-hand in-tree evidence)

- **MA-1 the edit-execution class**: neither adapter executes the edit — the HARNESS does (pi's built-in edit tool, `pkg/agent/pi/configwriter.go:160` "built-ins are read/bash/powershell/edit/write/grep/find/ls"; opencode's edit tool), and the adapters TRANSLATE: pi `toolcall_start/end` + `tool_execution_end.isError → ToolStatusError` (`pkg/agent/pi/client_events.go:244-347`; the history path fuses `toolResult` by toolCallId, `translate.go:308-344` — the edit + error-result shape pinned at `translate_test.go:84-88`); opencode `session.tool.input.started/called` (the input memoized — `rememberTool` MERGES, never replaces) → PART_START, `session.tool.success/failed` → PART_END completed/failed with `{"error": msg}` output (`pkg/agent/opencode/translate_abi.go:600-677`); the 2.4.5 edit keeps `oldString`/`newString` while the path key renames (`history_245_shape_test.go:160-186` — the #2318 drift domain). L4: `isFileEdit` keys on `oldString/newString` OR `oldStr/newStr` → `ToolDiffView` (`MessagePart.tsx:735-783`); the failed edit renders the error sibling (`MessagePart.toolErrors.test.tsx:234-253`).
- **MA-2 the undo class**: NO undo/rewind capability anywhere in the repo — by design. `pkg/session.CapRewind` exists but NO adapter advertises it (pi `adapter.go:801-809` "deliberately absent: rewind/fork/stash — Rule 12 pass-through posture"; opencode `adapter.go:1583-1596` "rewind/fork/stash are not implemented upstream"); `agent.Adapter` carries no Rewind verb (design 0049 Rule 12: "contain"); opencode 2.x's `session.revert.staged/cleared/committed` wire events are known-but-unhandled taxonomy (`wire/wire_v2.go:172-174` — no translator arm); the deployment runs snapshot-disabled (worklog 0746: `"snapshot": false` "disables the revert/undo feature"); the frontend has zero undo UI (only "This action cannot be undone." confirms). The class is the contract's documented-absence row: the §1.3 flag `undo.revert` OFF for BOTH harnesses, each with its citation — flag off = skipped loudly AND documented absent, never silently untested.
- **MA-3 the archive/delete class**: archive is a PLATFORM-level reversible marker (#1627 — typed `409 session_archived` read-only gate with documented carve-outs, fail-open with a loud log; `archived_visibility: verified|unverified` post-write verdict, #1879; idempotent bulk twins #1836; the #1755 cascade; the #2265 RC6 convergence re-archive — never a live-claim session). Delete is BOTH: the adapter verbs (opencode's typed-idempotent 404 "absence ≡ miss ≡ foreign → bare not_found" #2176; pi's .jsonl unlink) + the platform's #1882 propagation convergence (`PropagateSessionDeleted`: tombstone FIRST → deleted_at death-mark + recursive row removal → the SSE `session.status:deleted` broadcast on both streams; the user route, agentd's ephemeral carrier teardown, and the engine's authorized deletes ride the SAME sequence — fixed by #1887/#1897 after the ghost-row incident). Board tasks are NOT deleted — dead-evidence reclaim.
- **MA-4 the clear class**: there is NO session-clear verb anywhere (no ClearSession, no `/clear` slash command — the slashCommands registry is `/help, /compact, /model, /rename, /new, /abort` with exclusions documented by evidence). The clear behavior IS the pending-input lease lifecycle (#1310 epic-71/2a): "pending inputs are leases — an opencode ask exists exactly as long as a tool call is blocked on it; the harness drops it with NO lifecycle event when the turn aborts". Five OBSERVED clear paths: the answer (INPUT_RESOLVED fans out — browsers clear), the resolve-by-absence (#1310 S6: a harness 404 on an ANSWER is the resolution — the ses_f73747f8 stranded prompt was the founding incident), the lease diff (projected−live resolves, STRICT failure semantics), the reseed (invariant S8 — a restart never resurrects a stale ask), the idle (US-16.12's frontend clear).

## The deliverable

### `docs/harness-behavior-contract.md` — rev 7: the meta-action class inventory

- **NEW §2.11 (MA-1–MA-4)** in the RC rows' §2.10 format — each class: the definition, the pinned incident, the born-red shape, the pins' requirements with the pin layer named, the owning behavior arm; the "why this section exists" preamble + the plane's-shape note (edit harness-side / undo absent-by-design / archive platform-owned / delete both-sides / clear lease lifecycle) + the inventory's completeness rule.
- **§1.3 registry**: the `undo.revert` row (the inventory's one flag — OFF for both harnesses with the documented-absence citations; an adapter advertising CapRewind without this row's flip reddens).
- **§3 matrix**: the MA-1–MA-4 rows (UNIVERSAL except the undo rows' OFF bindings) + the reading-the-matrix note.
- **§0.1 charter-coverage note, §5 rule 8, §6** (the tier matrix's MA row + the gate paragraph): the contract now holds THREE inventories — B0–B9, RC-1–RC-8, MA-1–MA-4.

### `tests/harness/metaaction/metaaction_suite_test.go` (NEW) — the suite the two interface-level classes own

- **MA-1 `TestHarnessMetaActionEditExecution`** — per harness leg (pi's `ScriptedHarness` over a session dir; opencode's V1-wire `ScriptedHarness` over httptest — the adapters' exported doubles, ONE implementation): the apply arm (the settled turn carries the edit's tool part with oldString/newString/path preserved, state COMPLETED), the failure arm (ToolStatusError carrying the harness's verbatim text; the turn STILL settles — `fail.Error` nil, a tool failure is a PART failure), the history parity (the durable read carries BOTH shapes with the input + the verbatim failure; order-insensitive).
- **MA-2 `TestHarnessMetaActionUndoRegistryAgreement`** — the registry-agreement arm (no CapRewind/CapFork/CapStash on EITHER adapter — the `undo.revert=OFF` agreement) + the loud typed skip naming the flag with the documented-absence citations (§1.3's semantics made executable).
- The doubles grew the tool-call arm this suite needs (`ScriptedToolCall` + the `Tool` field on BOTH doubles — the adapters' domain; pi renders the toolCall content block + the SEPARATE toolResult record with an attempt-scoped callID (the fusion is by toolCallId — two same-named tool turns must not collide); opencode renders the flat 1.18.10+ state shape per attempt).

### `pkg/repolint/harness_behavior_coverage.go` + test — the gate enumerates the THIRD inventory

- The `metaActionStatement` pattern (`**MA-n —`) joins the B/RC enumeration; the gate holds all three lists bidirectionally (an MA class without its manifest row reddens — `TestHarnessBehaviorCoverage_MetaActionClassEnumerationReddens`, NEW, fixture-fixture born-red).

### `docs/harness-behavior-pins.json` — the manifest rows (the gate holds all lists to the same head)

- MA-1 (6 pins: the suite + pi translate + the #2287 family + the 2.4.5 wire shapes + the two vitest render pins), MA-2 (the suite), MA-3 (4 pins: the #1882 family, the #1879 family, the SSE archived streams, the typed-idempotent delete), MA-4 (3 pins: the resolve-by-absence matrix, the lease-diff clears, the US-16.12 idle-clear render). 22 enumerated × 97 executed pins, gate GREEN.

### `Makefile` — the battery's MA legs

- Five new battery lines (the MA block after B9's): the metaaction suite (`-tags integration`), the pi translation family, the 2.4.5 wire-shape family, the MA-3 handlers/agentd/opencode families, the MA-4 sessionstate family.

## The born-red A/B per #2416 (first-hand, scratch-only mutations, each reverted → re-verified green)

1. pi's `isError → ToolStatusError` mapping removed → the MA-1 failure arm RED (the failed edit renders completed) → revert → GREEN.
2. opencode's flat-state `tool.Input` assignment removed → the MA-1 apply arm RED (the input-drop shape, the #2318 class at the translation layer) → revert → GREEN.
3. opencode advertising `CapRewind` without a registry row → the MA-2 agreement arm RED ("add the §1.3 registry row FIRST") → revert → GREEN.
4. The gate's MA enumeration: the fixture-contract `**MA-1 —` statement without a manifest row → RED (the missing-row class) — asserted by the new gate test.

## Verification

- `go run ./cmd/repolint`: `ok: 22 enumerated behaviors × 97 executed pins all present and lane-included` (22 = B0–B9 + RC-1–RC-8 + MA-1–MA-4).
- The tier-1 battery's every leg executed green on this head (individually where the sandbox's 2G build-cache tmpfs forced grouping — the CI runner's normal cache runs `make harness-behavior-tier1` whole): the B1–B9 legs, the MA legs, the four fake-harness suites, stubrelay, the fleet-bounds families.
- The sandbox note: `make harness-behavior-tier1` fails mid-way HERE on `no space left on device` (the 2G tmpfs cache cannot hold cmd/workspace-agentd's k8s tree AND the suites simultaneously) — an environment constraint, not a wiring defect; each leg verified green after a cache clean, and the G4 gate independently proves every manifest pin's lane inclusion.
