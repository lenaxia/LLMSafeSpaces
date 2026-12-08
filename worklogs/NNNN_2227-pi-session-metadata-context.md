# Worklog: #2227 — pi session_metadata renders model / context_limit / agent_version

**Date:** 2026-12-07
**Related:** #2227 (this fix), #2175 (the seam client whose arm this fixes), #2219 (the compact-path work whose `SessionCompactionCapable` blocks this diff touches), the live investigation (paste.thekao.cloud/mike/6dd53b01739f4a3aa3688dc83b8615e2, workspace 08d4585f)

---

## The defect (observed live)

Every pi session's `session_metadata` row rendered `model`, `context_tokens`, `context_limit`, `context_fill`, and the tool's `agent_version` EMPTY — while `list_models` resolved the same session's model to a 1M context window. The UI context bar, compact-scheduling, and "spawn a parallel session" checks all saw an empty context for pi sessions.

## Root cause — three compounding gaps (the issue's own numbering)

1. **No model on the session row.** `Adapter.ListSessions` derives rows from the persisted `.jsonl` scan, and `scanSessionFile` folded only id/title/timestamps — the `model_change` records ARE in the file (every model resolution persists one, including the initial default) but never reached `session.Session.Model`, so the seam row's `Model` stayed nil.
2. **The limit lookup was gated on token evidence.** `mcpSessionMetadata` only called `client.ModelInfo` under `s.Model != nil && m.ContextTokens > 0` — and the pi arm answers prompt tokens 0 BY DESIGN (the unknown encoding: real numbers would cost one child attach per metadata row). With tokens hard-zeroed, the catalog lookup never ran even with the model known.
3. **agent_version read an unset field.** `sessions[0].Version` — the pi arm's rows never set Version, while the supervisor's `--version` probe (already collected for statusz, riding `harnessStatusSnapshot.AgentVersion`) sat unused.

## The fixes

1. **Fold the model from the transcript** (`sessionfile.go` → `adapter.go`): `sessionFileSummary.model()` returns the LAST `model_change` on the ACTIVE branch (the branch the leaf represents — a switch recorded on an abandoned steer never governed the session as it stands). Zero attach cost, works while pi is down, nil when the branch carries none (unknown, never guessed). `ListSessions` sets `Session.Model`; the seam arm maps it onto the row.
2. **Decouple the limit from usage** (`mcp_tools.go`): ModelInfo resolves whenever `s.Model != nil`; `context_fill` ALONE stays gated on `context_tokens > 0` (0 tokens is no-evidence, never a 0% bar). The pi arm memoizes the control-child catalog per CLIENT instance: the client is constructed once per tool invocation (`seamClientWithPassword`), so the memo's freshness horizon equals the opencode arm's per-invocation GET (whose server-side catalog is boot-frozen anyway) — and a metadata render over N rows spawns ONE ephemeral control child, not N (the per-row attach cost the 0-encoding exists to avoid).
3. **Version from the supervisor probe** (`seamclient.go` + `seam_client.go` + `sidecar_pi.go`): the arm stamps row `Version` from `WithSeamVersionProvider` — injected at the SAME wiring point and from the SAME harness-status snapshot as the busy truth (`wirePiSidecarAuthority`). Uninstalled/degraded → "" (unreported, honest). The metadata tool's `sessions[0].Version` render is untouched.
4. **Seam type** (`pkg/agent/seamclient.go`): the `SessionSummary.Model` anonymous struct became the named `SessionModelRef` (same field names, same JSON tags — the opencode arm decodes into it unchanged; the pi arm can now construct it). Wire shape identical.

## Parity (the acceptance pin)

- The opencode ARM (`pkg/agent/opencode`) is untouched — zero diff.
- The metadata render for opencode sessions with usage is byte-identical: `TestMCPSessionMetadata_AllSessions` (the pre-existing opencode pin: model `p/text`, tokens 1000, limit 2000, fill 0.5) green unchanged.
- The one shared-gate delta is the issue's mandated decouple: a model-bearing session with ZERO usage now renders `context_limit` (limit-without-fill) on BOTH arms — a strictly-more-informative extension, never a removal.

## Born-red pins (verified red against the pre-fix behavior, then green)

- `TestMCPSessionMetadata_PiHarness_ContextRendered` — model folds (`fixture/fixture-model`), context_limit resolves (1000, through the REAL bridge control RPC → the fake child's `get_available_models`), agent_version renders from the injected probe, context_fill ABSENT (the 0-encoding).
- `TestMCPSessionMetadata_PiHarness_CatalogMemoizedOnce` — three model-bearing sessions (pinmemo1–pinmemo3), one metadata call, exactly ONE `get_available_models` in the control child's command log.
- `TestMCPSessionMetadata_PiHarness_NoModelStaysUnknown` — a session with no `model_change` renders NO model/limit (honest unknown, never fabricated).
- `TestScanSessionFile_ModelFold` — the active-branch fold: latest switch wins, an off-branch switch (appended last but parented off the live chain) is ignored, no switches → nil.
- The fake pi child gained a `get_available_models` case (env-driven catalog, default one-model list) — the pins needed a real catalog answer through the bridge.

Born-red proof method: temporary in-place reverts of the three behavioral hunks (adapter fold, tool gate, version pass) → both metadata pins fail exactly at the pre-fix behaviors → restores verified byte-identical against pre-revert copies.

## Verification

`go build ./...`, `go vet ./pkg/agent/... ./cmd/workspace-agentd/...`, `make fmt-check`, `make imports-check` (with GOBIN redirected — the default toolchain bin dir is read-only in this sandbox) all clean. `pkg/agent/...` fully green; `cmd/workspace-agentd` green except the two pre-existing `TestSupervisePiSubprocess_*` port-collision failures — verified IDENTICAL at the base head (the documented environment red, not this change's delta).

## Incident: the shared-stash race (process note, not a code delta)

Mid-task, a concurrent sibling session's `git stash` operations crossed with mine on the SHARED `.git` stash stack: my "2227-wip" stash was popped into `/workspace/LLMSafeSpaces` (on a foreign branch), and the sibling's 5-file WIP landed in my worktree. Recovered BOTH sides: my change set restored byte-faithfully (verified against /tmp backups for 3 files, diff-verified against the foreign branch's base for the rest — the two files whose bases differed between main and that branch re-patched to main's shape) and committed before any further shared-ref operation; the sibling's WIP re-stashed at the stack top under a loud "2226-wip RESCUED" message (+ /tmp/opencode/2226-rescue/ backup) and the foreign worktree restored to HEAD. The sibling session (ethereal-monastery-prosper) was notified by message. Lesson recorded: `git stash` on a multi-session shared `.git` is a race — commit to the branch instead.
