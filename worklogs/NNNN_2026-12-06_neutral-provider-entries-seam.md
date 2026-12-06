# Worklog: #2193 — neutral typed provider entries at the AgentConfigWriter seam (pi audit F1)

**Date:** 2026-12-06
**Session:** refactor the Providers source from opencode-owned formatter bytes (AgentProvidersChange.Formatted) to agent-neutral typed entries (ProviderEntry) — the MCPServerEntry precedent — deleting the pi writer's ~150 lines of foreign-format parsing (incl. the speculative pi-native dual-shape probe)
**Status:** Complete

---

## Objective

Issue #2193 (pi-epic audit F1, ranked #1 NEEDS-REFACTOR): `AgentProvidersChange.Formatted` carried opencode-owned formatter output even on the pi arm — the pi writer parsed opencode-shaped JSON back into its own entries (`pkg/agent/pi/configwriter.go:1297-1360`, a dual-shape probe whose second shape was speculative). Dependency-direction violation: arm pi understood sibling arm opencode's output. The third-harness test — "would a third harness implement cleanly?" — failed here.

Fix per the issue's prescribed shape: neutral typed provider entries at the seam; each arm's writer renders its own format.

---

## Work Completed

### The seam (`pkg/agent/agentconfig.go`)

`AgentProvidersChange.Formatted []byte` → `Providers []ProviderEntry`. New agent-neutral types: `ProviderEntry{ID, APIKey, BaseURL, Models, Default}` and `ProviderModelEntry{ID, Name, ContextLimit, OutputLimit, Attachment}` (attachment stays tri-state — `*bool`, nil = undeclared). `Default` carries the credential's declared default model ("providerID/modelID") so the interchange view's first-wins rule survives without the formatter's embedded `"model"` key. Empty slice = clear (the `MCPServerChange.Servers` contract).

### opencode arm (`pkg/agent/opencode`)

- `format.go`: `FormatInterchangeConfig` deleted (its only caller was the deleted `providerInterchangeFormatter`). The #1300 zen-skip rule moved to one exported home, `AuthStoreDelivered(p secrets.LLMProviderData) bool` — opencode-ARM knowledge, reused by `formatConfig` and the platform's selection point. `FormatOpenCodeConfig` is byte-unchanged (the boot chain's FlushProviders parity path).
- `configwriter.go`: `SetProviders`/`setProvidersLocked` take `[]agent.ProviderEntry` and RENDER the provider map through the same internal structs the formatter uses (`opencodeProvider` & co.) with formatConfig's rules verbatim: npm ⇔ BaseURL, options omitempty, limit emitted only when BOTH values non-zero, attachment tri-state, duplicate ids last-wins. `Apply`'s Providers branch: non-empty sets, empty clears.

### pi arm (`pkg/agent/pi`)

`parseProvidersFormatted`/`parseOpenCodeProviders`/`parsePiProviders` demolished (the foreign-format parse + the speculative `{"providers": …}` probe). `Apply` converts the neutral entries directly (`providersFromAgentEntries`, ~35 lines): the opencode-shape parse's values, with ONE intended departure — half-declared limit pairs ({ContextLimit>0, OutputLimit:0} and the mirror) now pass through per-field instead of being dropped (the old formatter→parse round-trip applied opencode's both-or-omit rule; an intended decoupling, see Key Decisions 6) — API stays "" (the pi-native `api` discriminator's authority is the disk capture, `loadExistingModels`), the relay id is skipped (the Relay source owns it), models sorted for deterministic renders. Golden renders byte-identical with ZERO testdata changes (no golden exercises a half pair — the class is pinned separately by `TestApply_ProviderEntries_HalfLimitPair`).

### Platform (`cmd/workspace-agentd`)

- `providerInterchangeFormatter` (the harness-keyed formatter) → `providerInterchangeEntries` at the same ONE selection point (`boot_harness.go`): staged data → neutral entries with the view keyed on harness — opencode excludes `AuthStoreDelivered` credentials (auth-store merge is their delivery path), pi carries the FULL set (auth.json first-party delivery; the paying-user zen relay-bypass key rides the entries). nil = nothing staged (the no-op); non-nil empty = staged-but-all-filtered (the CLEAR payload — byte-parity with the formatter's `"provider": {}` render the writer dropped).
- The pi materialize chain's embedded-model capture: the formatter-bytes `json.Unmarshal` → `firstDefaultModel(entries)` — the same first-wins rule over the view's kept entries.
- The runtime re-apply (`secrets.go`) applies the entries through the seam; the "format providers failed" error class is gone (no byte formatting left to fail).

### Tests

- pi goldens + landed + idempotence: ZERO testdata changes; the suite helper `opencodeShapedProviders()` (opencode-shaped bytes) → `agentShapedProviders()` (the same staged set as neutral entries).
- The speculative pi-native seam-shape test deleted with its authority; the pi-native `api` round-trip pin re-pointed at its REAL authority — the disk capture (`loadExistingModels`).
- New pins: `TestApply_ProviderEntries_ByteParityWithFormatter` (opencode: runtime Apply(entries) ≡ boot flow formatter-bytes → loadExisting → Rebuild, byte-identical — empirically proving rebuildLocked's compact+re-marshal makes stored whitespace irrelevant); `TestApply_ProviderEntries_HalfLimitPair` (pi, review r2: half-declared limit pairs render per-field — pointer decode pins the undeclared key ABSENT; discriminates both-or-omit from pass-through, the vacuous-golden class); `TestThirdHarness_*` (pkg/agent: a minimal third arm implements the seam over the neutral entries alone — in-package tests cannot import either arm, so the isolation is structural); `TestProviderInterchangeEntries_*` (harness-keyed views, nil-vs-empty contract, default first-wins over KEPT entries); `TestAuthStoreDelivered` (the predicate's truth table).
- The opencode malformed-JSON error-path test deleted with the parse it pinned (the entries render is infallible by construction); the write-failure rollback path pin remains.

---

## Key Decisions

1. **The staged→entries conversion lives at the platform selection point** (boot_harness.go), not in either arm: the field mapping is agent-neutral prep; the zen-skip VIEW is opencode-arm knowledge exported as `AuthStoreDelivered` — mirrors the `StagedMCPServers()` → `agent.MCPServerEntry` conversion one function over.
2. **The opencode writer renders from entries through the formatter's own structs** rather than parsing its own formatted bytes back: one render-rule home per arm, pinned byte-identical by the parity test.
3. **`Default` rides the entries** rather than a side-channel: the pi chain's model step needs the formatter's first-wins rule, and a third harness needs the same datum — it's credential data, not opencode format.
4. **All-zen staged on opencode yields a non-nil EMPTY slice (clear), not nil (no-op)** — byte-parity with the old behavior where the formatter's `"provider": {}` bytes reached the writer and rebuild dropped the key (clearing prior providers). A nil here would have RETAINED stale providers — a behavioral regression disguised as a simplification.
5. **`SetProviders` converted to entries** (byte-based ingest deleted): it had zero production callers (the interface is Apply; the boot path is FlushProviders + loadExisting); keeping a second byte-parse ingest path would have preserved exactly the ambiguity the issue demolishes.
6. **Half-declared limit pairs pass through per-field on the pi arm — an intended decoupling, not a parity break** (review r2): ContextLimit/OutputLimit are independent declarations (independent `ModelContextLimits`/`ModelOutputLimits` maps, pkg/secrets/injection.go:727-761), and the old pipeline's drop of half pairs was the opencode formatter's BOTH-OR-OMIT rule — opencode's own format constraint (its `limit` block requires context+output together) — leaking through the seam, exactly the foreign-format semantics #2193 demolishes. pi's native typed-source precedent (the Relay source, rendered by the same `providerSourceModel` → `modelJSON` path) has ALWAYS passed limits through per-field; the pi arm now matches itself. opencode's both-or-omit stays in the opencode arm (its own format rule, pinned by `format_test.go`). The pi semantics is pinned by `TestApply_ProviderEntries_HalfLimitPair` (pointer decode: nil pins the undeclared key absent); production reachability is real (the independent maps), the goldens never exercised the class, and the old drop was silent data loss of a declared cap.

---

## Blockers

None.

---

## Tests Run

- `go test ./pkg/agent/ ./pkg/agent/opencode/ ./pkg/agent/pi/ ./pkg/agentd/secrets/ ./pkg/secrets/ -count=1` — all ok.
- `go test ./cmd/workspace-agentd/ -count=1` (full suite) — two pre-existing environment flakes fail IDENTICALLY on unmodified origin/main (`TestSupervisePiSubprocess_GracefulShutdown`, `TestSupervisePiSubprocess_RepeatSignalExitsAtOnce` — subprocess-signal tests, unrelated to the seam; verified against a clean main worktree); `TestPiAdmitterWindowIdempotenceReDrive` flakes under the watchdog tests' load, passes in isolation on both trees. All seam/materialize/interchange tests green.
- `make fmt-check` clean; `go vet ./...` clean; `go build ./...` clean.

---

## Next Steps

AI review of PR (branch `fix/2193-neutral-provider-entries-seam`) until APPROVED; orchestrator merges.

---

## Files Modified

- `pkg/agent/agentconfig.go` — the neutral seam types
- `pkg/agent/opencode/format.go` — `AuthStoreDelivered`; `FormatInterchangeConfig` deleted
- `pkg/agent/opencode/configwriter.go` — entries-based provider render
- `pkg/agent/pi/configwriter.go` — `providersFromAgentEntries`; the parse trio deleted
- `cmd/workspace-agentd/boot_harness.go` — `providerInterchangeEntries` + `firstDefaultModel`; `providerInterchangeFormatter` deleted
- `cmd/workspace-agentd/secrets.go` — the runtime re-apply through the entries
- Tests: `pkg/agent/agentconfig_test.go`, `pkg/agent/thirdharness_test.go` (new), `pkg/agent/opencode/configwriter_test.go`, `pkg/agent/opencode/configwriter_apply_test.go`, `pkg/agent/opencode/format_test.go`, `pkg/agent/pi/configwriter_test.go`, `pkg/agent/pi/configwriter_golden_test.go`, `pkg/agent/pi/configwriter_landed_test.go`, `cmd/workspace-agentd/boot_harness_test.go`
- Docs: `README-LLM.md` (the Providers living-section lines), `docs/architecture/secrets.md` (the reload sequence — was stale pre-#2193)
