# Worklog: Vendor-agnostic Bedrock model IDs

**Date:** 2026-12-27
**Session:** tsk-yeasty-toolbar-leaves — stop assuming Bedrock == Anthropic (OpenAI-on-Bedrock GPT-6.2 Sol / GPT-6.3 Astra, Claude Fable 5.2)
**Status:** Complete

---

## Objective

The platform recognized a Bedrock model ID only when its vendor segment
was `anthropic.`. llmsafespaces-aws-cdk PR #25 (merged) added
`global.anthropic.claude-fable-5-2` and `us.`/`global.openai.gpt-6.2-sol`
and `us.`/`global.openai.gpt-6.3-astra` to the IAM-invokable set and the
`BEDROCK_INVOKE_MODEL_IDS` ConfigMap value. Find every Anthropic-assumption
site and make each one vendor-agnostic, using an explicit vendor set.

---

## Work Completed

### Inherited salvage

A previous attempt left uncommitted work in `/workspace/wt-bedrock-vendor`
on a base 4 commits behind origin/main. The handoff pointer
(PR #2542, `fix/load-earlier-only-at-top`) belonged to a different task
(tsk-swarthy-sturgeon-strolls) and was not used. I checked the salvaged
diff, rebased it onto origin/main (stash → reset → pop, no conflicts), and
finished it.

### Anthropic-assumption sites (origin/main line numbers) and how each was resolved

1. `api/internal/handlers/policies.go:219` `isBedrockModelID` and `:240`
   `isPlausibleRegionPrefix`: only `anthropic.` / `<a-z{1,6}>.anthropic.`
   were recognized, so `global.openai.gpt-6.2-sol` was classed as
   non-Bedrock and skipped `rejectedBedrockModelIDs` subset validation.
   I deleted both. Callers now use `secrets.IsBedrockModelID`
   (new `pkg/secrets/bedrock_model_id.go`), which uses explicit
   `BedrockModelVendors` = {anthropic, openai} and
   `BedrockRegionPrefixes` = {us, us-gov, eu, apac, au, ca, jp, in, global}.
   It allows at most one region prefix, matches on prefixes rather than
   counting dot-separated parts (the model segment can contain dots), and
   requires a non-empty model segment.
2. `pkg/secrets/credential_identity.go:144` `BedrockInvokeModelIDs`
   fallback: added the 5 new profile IDs in the same order as the CDK
   (us.* then global.*). Fable is global-only, matching the CDK grant.
   Bare `openai.*` IDs are not listed because in-Region invocation is
   unsupported. Pinned by `TestBedrockInvokeModelIDs_FallbackPinned`.
   `TestResolveBedrockInvokeModelIDs_CDKValue_MatchesFallback` checks
   that the CDK ConfigMap literal parses to exactly the fallback.
3. `api/internal/handlers/models_handler.go:~283` Bedrock catalog filter:
   no code change. It filters by exact membership in the invokable set,
   which is already vendor-neutral. A bare `openai.gpt-6.2-sol` is dropped
   and `global.openai.gpt-6.2-sol` is served. Test extended in `models_test.go`.
4. `api/internal/app/secrets_adapters.go:1186` `resolveBedrockInvokeModelIDs`:
   no code change. It splits on commas and is vendor-agnostic; dotted
   OpenAI model segments survive intact. New tests cover the CDK value
   and an end-to-end mixed-vendor seed that passes `LLMProviderData.Validate`.
5. `pkg/agent/opencode/configwriter.go:1263` `openCodeProviderFromEntry`:
   the IRSA branch returned region-only and dropped the seeded model map.
   That broke parity with the boot formatter, so after a runtime re-render
   opencode depended on its own catalog to know an OpenAI-on-Bedrock
   profile existed. It now renders models through the shared
   `openCodeModelsFromEntry`. The output has no npm override and no
   per-model options beyond name/limit/attachment, so nothing
   Anthropic-only is applied. Tests are in
   `pkg/agent/opencode/bedrock_vendor_render_test.go`, including
   boot/runtime byte parity.
6. `pkg/agent/pi/configwriter.go` `buildModelsJSON`: no code change. The
   IRSA Bedrock entry is models-only: id + name, no api/baseUrl/apiKey,
   no reasoning/thinking keys. Pinned by
   `pkg/agent/pi/bedrock_vendor_render_test.go`.
7. `frontend/src/components/org-admin/OrgSettingsTab.tsx:372`
   `isBedrockModelIdLike`: this also split on dots and only accepted
   anthropic. A stored `global.openai.gpt-6.2-sol` (4 dot-separated parts)
   was routed to the free-text textarea instead of the Bedrock checkbox
   picker. I moved it to `frontend/src/lib/bedrockModelId.ts`, where it
   mirrors the Go sets, and table-tested it in `bedrockModelId.test.ts`.
8. `api/internal/handlers/bedrock_status.go:248` and the
   `BedrockStatusPanel` / `BedrockModelPicker` UI: they had no vendor
   labels. They render raw IDs. I only updated a doc-comment reference.

---

## Key Decisions

- I used an explicit vendor allowlist rather than "anything with a dot".
  A looser rule would reject custom-endpoint IDs such as `acme.large`.
  Widening the set has to be done on purpose, and a test pins it.
- The region set includes `global`. It also includes the real AWS
  geographic prefixes `us-gov`, `au`, `ca`, `jp`, `in`, which replace the
  old loose `[a-z]{1,6}` rule. `mars.anthropic.x` is now non-Bedrock.
  This is fail-safe: such an ID was never invokable anyway.
- The shape helper lives in `pkg/secrets`, next to `BedrockInvokeModelIDs`,
  so its pin test can assert that every fallback entry classifies as Bedrock.

---

## Blockers

None.

---

## Tests Run

The commands and outputs are in the PR's gate-evidence comments. Go tests
and lint ran one package at a time, after checking the memory gate:
`go test ./pkg/secrets/ ./pkg/agent/opencode/ ./pkg/agent/pi/`,
`go test ./api/internal/handlers/ -run 'Bedrock|Policy|Models'`, and
`go test ./api/internal/app/ -run 'Bedrock'`, plus
`golangci-lint run --concurrency 1` on each of those five packages.

Born-red runs:
- The policy PUT rejection tests fail against origin/main's
  `policies.go` (200 instead of 400).
- `TestApply_IRSABedrock_OpenAIModels_RenderedUnderAmazonBedrock` and
  `TestApply_IRSABedrock_ByteParityWithFormatter` fail when the IRSA
  branch of `openCodeProviderFromEntry` is reverted to region-only (the
  `models` key is missing, and the runtime render diverges from the boot
  formatter).

I did **not** run the frontend vitest (`bedrockModelId`, `OrgSettingsTab`)
locally because node_modules is not installed in this memory-constrained
pod. CI's Frontend job covers it.

`TestListModels_FiltersNonInvokableBedrockEntries` skips locally because
port 4096 is reserved in the sandbox. CI runs it.

---

## Next Steps

- When the CDK `BEDROCK_INVOKE_MODELS` records change, update
  `secrets.BedrockInvokeModelIDs`, `cdkBedrockInvokeModelIDsValue` in
  `api/internal/app/secrets_adapters_test.go`, and (for a new vendor)
  `secrets.BedrockModelVendors` plus `frontend/src/lib/bedrockModelId.ts`.
  This is a cross-repo pin and nothing enforces it automatically.

---

## Files Modified

- pkg/secrets/bedrock_model_id.go (new)
- pkg/secrets/bedrock_model_id_test.go (new)
- pkg/secrets/credential_identity.go
- api/internal/handlers/policies.go
- api/internal/handlers/policies_test.go
- api/internal/handlers/bedrock_status.go
- api/internal/handlers/models_test.go
- api/internal/app/secrets_adapters_test.go
- pkg/agent/opencode/configwriter.go
- pkg/agent/opencode/bedrock_vendor_render_test.go (new)
- pkg/agent/pi/bedrock_vendor_render_test.go (new)
- frontend/src/lib/bedrockModelId.ts (new)
- frontend/src/lib/bedrockModelId.test.ts (new)
- frontend/src/components/org-admin/OrgSettingsTab.tsx
- worklogs/NNNN_2026-12-27_bedrock-vendor-agnostic-ids.md (new)
